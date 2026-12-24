//go:build integration

package command_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/command"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// Only skip the final startup of the private service images. Compose runs
// postgres, the bootstrap script, pg_dump and the volume reset as usual.
type postgresOnly struct{ stack.ExecDocker }

func (d postgresOnly) Run(ctx context.Context, args ...string) error {
	if slices.Contains(args, "--wait") && args[len(args)-1] != "postgres" {
		return nil
	}
	return d.ExecDocker.Run(ctx, args...)
}

func TestDumpAndReset(t *testing.T) {
	if os.Getenv("BASEVEO_CLI_TEST_DUMP") != "1" {
		t.Skip("requires Docker Compose and postgres:18")
	}
	root := t.TempDir()
	cfg := project.NewConfig("dump-" + strings.ToLower(rand.Text()[:12]))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	cfg.Database.Port = listener.Addr().(*net.TCPAddr).Port
	require.NoError(t, listener.Close())
	secrets, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)
	files, err := project.Scaffold(cfg, secrets)
	require.NoError(t, err)
	require.NoError(t, project.Write(root, files))
	docker := postgresOnly{stack.ExecDocker{Output: os.Stderr}}
	local := stack.New(root, cfg, docker)
	var out bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return command.Run(t.Context(), command.Environment{WorkingDirectory: root, Version: "dev", Random: rand.Reader, Docker: docker, Stdout: &out, Stderr: io.Discard}, args)
	}
	require.ErrorIs(t, run("db", "dump"), command.ErrStackStopped)
	t.Cleanup(func() { require.NoError(t, local.Down(context.Background(), true)) })
	require.NoError(t, run("db", "reset", "--yes"))
	connect := func() *pgxpool.Pool {
		config, err := project.PoolConfig(project.LocalDatabaseURL(cfg, secrets), cfg.Database.Schema)
		require.NoError(t, err)
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		return pool
	}
	pool := connect()
	const value = "first\n\\restrict example\n\\unrestrict example\nlast"
	_, err = pool.Exec(t.Context(), `
 CREATE SCHEMA billing;
 CREATE TABLE public.items (id integer PRIMARY KEY, title text);
 CREATE TABLE billing.lines (item integer REFERENCES public.items);
 CREATE VIEW public.summary AS SELECT title FROM public.items;
 CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS 'SELECT 42';
 ALTER TABLE public.items ENABLE ROW LEVEL SECURITY;
 CREATE POLICY readable ON public.items FOR SELECT USING (true);
 GRANT SELECT ON public.items TO anon;
 CREATE SCHEMA baseveo_studio;
 CREATE TABLE baseveo_studio.scripts (body text);
 INSERT INTO baseveo_studio.scripts VALUES ('excluded');
 CREATE SCHEMA storage;
 CREATE SCHEMA realtime;
 CREATE SCHEMA rest;
 CREATE SCHEMA baseveo;
 CREATE SCHEMA baseveo_migrations;
 CREATE SCHEMA cron;
 `)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), "INSERT INTO public.items VALUES (1,$1)", value)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), "INSERT INTO billing.lines VALUES (1)")
	require.NoError(t, err)
	pool.Close()
	for _, schema := range []string{"auth", "storage", "realtime", "rest", "baseveo", "baseveo_guard", "baseveo_studio", "baseveo_migrations", "cron", "pg_catalog", "information_schema", "*"} {
		require.ErrorContains(t, run("db", "dump", "--schema", schema), "not an application schema")
	}
	migration := filepath.Join(root, project.MigrationsFolder, "20261212120000_dump.sql")
	seed := filepath.Join(root, project.SeedFile)
	require.NoError(t, run("db", "dump", "--file", migration))
	require.NoError(t, run("db", "dump", "--data-only", "-o", seed))
	for _, path := range []string{migration, seed} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
		data, err := os.ReadFile(path) //nolint:gosec // fixture under t.TempDir
		require.NoError(t, err)
		require.NotContains(t, string(data), "baseveo_studio")
		require.NotContains(t, string(data), "excluded")
	}
	require.NoError(t, run("db", "reset", "--yes"))
	require.Contains(t, out.String(), "seed: applied baseveo/seed.sql")
	pool = connect()
	var title string
	err = pool.QueryRow(t.Context(), `SELECT title FROM public.summary CROSS JOIN billing.lines
 WHERE item=1 AND public.answer()=42 AND has_table_privilege('anon','public.items','SELECT')
 AND EXISTS (SELECT FROM pg_policies WHERE tablename='items' AND policyname='readable')`).Scan(&title)
	require.NoError(t, err)
	require.Equal(t, value, title)
	pool.Close()
	require.NoError(t, os.WriteFile(seed, []byte("-- café\nINVALID SQL;"), 0600))
	require.ErrorContains(t, run("db", "reset", "--yes"), "line 2")
	pool = connect()
	var count int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.items").Scan(&count))
	require.Zero(t, count)
	pool.Close()
	require.NoError(t, os.Remove(seed))
	require.NoError(t, run("db", "reset", "--yes"))
	require.NoError(t, run("stop"))
	require.ErrorIs(t, run("db", "dump"), command.ErrStackStopped)
}
