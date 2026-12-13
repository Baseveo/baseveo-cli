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
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/migrate"

	"github.com/baseveo/baseveo-cli/internal/command"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// The database is the stack's own, reached through BASEVEO_DB_URL as through an SSH tunnel. Its
// users come from 10-baseveo-users.sh, the script that also prepares a baseveo-infra server.
func TestRemotePush(t *testing.T) {
	if os.Getenv("BASEVEO_CLI_TEST_DUMP") != "1" {
		t.Skip("requires Docker Compose and postgres:18")
	}
	root := t.TempDir()
	config := project.NewConfig("push-" + strings.ToLower(rand.Text()[:12]))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	config.Database.Port = listener.Addr().(*net.TCPAddr).Port
	require.NoError(t, listener.Close())
	secrets, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)
	files, err := project.Scaffold(config, secrets)
	require.NoError(t, err)
	require.NoError(t, project.Write(root, files))
	docker := postgresOnly{stack.ExecDocker{Output: os.Stderr}}
	databaseURL := project.LocalDatabaseURL(config, secrets)
	run := func(answer string, arguments ...string) (string, error) {
		var output bytes.Buffer
		err := command.Run(t.Context(), command.Environment{
			Version:          "dev",
			Stdin:            strings.NewReader(answer),
			Stdout:           &output,
			Stderr:           io.Discard,
			Docker:           docker,
			Random:           rand.Reader,
			Getenv:           func(string) string { return databaseURL },
			WorkingDirectory: root,
		}, arguments)
		assert.NotContains(t, output.String(), secrets.APIDatabasePassword)
		if err != nil {
			assert.NotContains(t, err.Error(), secrets.APIDatabasePassword)
		}
		return output.String(), err
	}
	t.Cleanup(func() {
		require.NoError(t, stack.New(root, config, docker).Down(context.Background(), true))
	})
	_, err = run("", "db", "reset", "--yes")
	require.NoError(t, err)
	poolConfig, err := project.PoolConfig(databaseURL, config.Database.Schema)
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(t.Context(), poolConfig)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	exists := func(relation string) bool {
		var found bool
		require.NoError(t, pool.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", relation).Scan(&found))
		return found
	}
	write := func(name, content string) {
		path := filepath.Join(root, filepath.FromSlash(project.MigrationsFolder), name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	write("20261213100000_create.sql", "CREATE TABLE items (id int); GRANT SELECT ON items TO anon;")
	write("20261213110000_add.sql", "ALTER TABLE missing ADD COLUMN title text;")

	// No service ran on this database yet, so it has no baseveo schema.
	_, err = run("", "db", "push", "--remote", "--yes")
	require.ErrorContains(t, err, "this database has no baseveo schema")
	require.False(t, exists("baseveo_migrations.schema_migrations"))

	// What the services do when they start.
	require.NoError(t, migrate.Run(t.Context(), pool, migrate.Plan{Schema: "rest", Files: fstest.MapFS{}, EnsureRoles: true}))

	_, err = run("", "db", "push", "--remote", "--yes")
	require.ErrorContains(t, err, "none was applied")
	require.False(t, exists("public.items"))
	require.False(t, exists("baseveo_migrations.schema_migrations"))

	write("20261213110000_add.sql", "ALTER TABLE items ADD COLUMN title text;")
	for _, arguments := range [][]string{{"db", "push", "--dry-run"}, {"db", "push", "--remote", "--dry-run"}} {
		output, err := run("", arguments...)
		require.NoError(t, err)
		require.Contains(t, output, "20261213110000_add.sql")
		require.False(t, exists("public.items"))
	}
	_, err = run("no\n", "db", "push", "--remote")
	require.ErrorIs(t, err, command.ErrCancelled)
	require.False(t, exists("public.items"))

	output, err := run("yes\n", "db", "push", "--remote")
	require.NoError(t, err)
	require.Contains(t, output, "Applied 20261213100000_create.sql\nApplied 20261213110000_add.sql\n")
	var recorded, columns int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM baseveo_migrations.schema_migrations),
 (SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'items')`).Scan(&recorded, &columns))
	require.Equal(t, 2, recorded)
	require.Equal(t, 2, columns)

	// Both commands read the same record.
	for _, arguments := range [][]string{{"db", "push", "--remote"}, {"db", "push"}} {
		output, err := run("", arguments...)
		require.NoError(t, err)
		require.Equal(t, "No pending migration.\n", output)
	}

	databaseURL = strings.Replace(databaseURL, secrets.APIDatabasePassword, "wrong-password", 1)
	_, err = run("", "db", "push", "--remote")
	require.ErrorContains(t, err, "is the SSH tunnel open?")
	require.NotContains(t, err.Error(), "wrong-password")
}
