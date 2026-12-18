//go:build integration

package command_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/url"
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
	"github.com/baseveo/baseveo-cli/internal/migration"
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
	runWith := func(stdin io.Reader, arguments ...string) (string, error) {
		var output bytes.Buffer
		err := command.Run(t.Context(), command.Environment{
			Version:          "dev",
			Stdin:            stdin,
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
	run := func(answer string, arguments ...string) (string, error) {
		return runWith(strings.NewReader(answer), arguments...)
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

	// What the services do when they start, as baseveo_platform: the helpers belong to it.
	platformConfig, err := project.PoolConfig(userURL(t, databaseURL, "baseveo_platform", secrets.PlatformDatabasePassword), config.Database.Schema)
	require.NoError(t, err)
	platform, err := pgxpool.NewWithConfig(t.Context(), platformConfig)
	require.NoError(t, err)
	t.Cleanup(platform.Close)
	require.NoError(t, migrate.Run(t.Context(), platform, migrate.Plan{Schema: "rest", Files: fstest.MapFS{}, EnsureRoles: true}))
	// A server newer than this CLI: its helper differs from the one roles.sql would write.
	_, err = platform.Exec(t.Context(), `CREATE OR REPLACE FUNCTION baseveo.role() RETURNS text
		LANGUAGE sql STABLE AS $$ SELECT 'from a newer server' $$`)
	require.NoError(t, err)
	helpers := func() string {
		var state string
		require.NoError(t, pool.QueryRow(t.Context(), `
			SELECT string_agg(format('%s %s %s %s', oid::regprocedure, proowner::regrole, proacl, md5(pg_get_functiondef(oid))), E'\n' ORDER BY oid::regprocedure::text)
			FROM pg_proc WHERE pronamespace = 'baseveo'::regnamespace`).Scan(&state))
		return state
	}
	serverHelpers := helpers()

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
	// An applied migration edited afterwards: the same refusal locally and remotely, dry run or not.
	write("20261213100000_create.sql", "CREATE TABLE items (id bigint); GRANT SELECT ON items TO anon;")
	var refusals []string
	for _, arguments := range [][]string{{"db", "push", "--dry-run"}, {"db", "push", "--remote", "--dry-run"}, {"db", "push", "--remote", "--yes"}} {
		_, err := run("", arguments...)
		require.ErrorIs(t, err, migrate.ErrChanged)
		refusals = append(refusals, err.Error())
	}
	require.Equal(t, refusals[0], refusals[1])
	require.Equal(t, refusals[0], refusals[2])
	write("20261213100000_create.sql", "CREATE TABLE items (id int); GRANT SELECT ON items TO anon;")

	// The push left the server's helpers as they were, and the project's grants work.
	require.Equal(t, serverHelpers, helpers())
	var granted bool
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT has_table_privilege('anon', 'public.items', 'SELECT')").Scan(&granted))
	require.True(t, granted)

	write("20261213120000_more.sql", "CREATE TABLE more_items (id int); GRANT SELECT ON more_items TO authenticated;")
	// The batch changes between the confirmation and the push: nothing applies, nothing is announced.
	late := filepath.Join(root, filepath.FromSlash(project.MigrationsFolder), "20261213130000_late.sql")
	for _, change := range []func(){
		func() { write("20261213120000_more.sql", "CREATE TABLE more_items (id bigint);") },
		func() { write("20261213130000_late.sql", "CREATE TABLE late_items (id int);") },
	} {
		output, err := runWith(answerAfter(change), "db", "push", "--remote")
		require.ErrorIs(t, err, migrate.ErrPlanChanged)
		require.ErrorContains(t, err, "db push --dry-run")
		require.NotContains(t, output, "Applied")
		require.False(t, exists("public.more_items"))
		require.False(t, exists("public.late_items"))
		write("20261213120000_more.sql", "CREATE TABLE more_items (id int); GRANT SELECT ON more_items TO authenticated;")
		require.NoError(t, os.RemoveAll(late))
	}
	// An older CLI runs roles.sql before the migrations, in the same transaction: nothing applies.
	err = migrate.Run(t.Context(), pool, migrate.Plan{
		Schema:      "baseveo_migrations",
		Files:       os.DirFS(filepath.Join(root, filepath.FromSlash(project.MigrationsFolder))),
		EnsureRoles: true,
	})
	require.ErrorContains(t, err, "permission denied for schema baseveo")
	require.False(t, exists("public.more_items"))
	require.Equal(t, serverHelpers, helpers())

	// A superuser connection could change the platform's objects: refused, even with --yes.
	apiURL := databaseURL
	databaseURL = userURL(t, apiURL, "baseveo", secrets.PostgresPassword)
	_, err = run("", "db", "push", "--remote", "--yes")
	require.ErrorIs(t, err, migration.ErrSuperuser)
	require.False(t, exists("public.more_items"))

	// A server whose guard is off is refused too, even for a dry run.
	superuser, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(superuser.Close)
	_, err = superuser.Exec(t.Context(), "ALTER EVENT TRIGGER baseveo_guard_ddl DISABLE")
	require.NoError(t, err)
	databaseURL = apiURL
	for _, arguments := range [][]string{{"db", "push", "--remote", "--yes"}, {"db", "push", "--remote", "--dry-run"}} {
		_, err = run("", arguments...)
		require.ErrorIs(t, err, migration.ErrUnprotectedServer)
	}
	require.False(t, exists("public.more_items"))
	_, err = superuser.Exec(t.Context(), "ALTER EVENT TRIGGER baseveo_guard_ddl ENABLE ALWAYS")
	require.NoError(t, err)

	output, err = run("", "db", "push", "--remote", "--yes")
	require.NoError(t, err)
	require.Contains(t, output, "Applied 20261213120000_more.sql\n")
	require.Equal(t, serverHelpers, helpers())

	// Another push applies the batch between this one's confirmation and its push.
	write("20261213140000_last.sql", "CREATE TABLE last_items (id int);")
	output, err = runWith(answerAfter(func() {
		_, err := run("", "db", "push", "--remote", "--yes")
		require.NoError(t, err)
	}), "db", "push", "--remote")
	require.ErrorIs(t, err, migrate.ErrPlanChanged)
	require.ErrorContains(t, err, "20261213140000_last.sql is no longer pending")
	require.NotContains(t, output, "Applied")
	var lastRecords int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM baseveo_migrations.schema_migrations WHERE version = '20261213140000_last.sql'").Scan(&lastRecords))
	require.Equal(t, 1, lastRecords)

	databaseURL = strings.Replace(databaseURL, secrets.APIDatabasePassword, "wrong-password", 1)
	_, err = run("", "db", "push", "--remote")
	require.ErrorContains(t, err, "is the SSH tunnel open?")
	require.NotContains(t, err.Error(), "wrong-password")
}

// userURL is databaseURL with another user and password.
func userURL(t *testing.T, databaseURL, user, password string) string {
	t.Helper()
	address, err := url.Parse(databaseURL)
	require.NoError(t, err)
	address.User = url.UserPassword(user, password)
	return address.String()
}

// answerAfter answers yes once change has run: change lands between the confirmation the CLI
// asked for and its push, at the same moment on every run.
func answerAfter(change func()) io.Reader {
	return &changingAnswer{change: change, answer: strings.NewReader("yes\n")}
}

type changingAnswer struct {
	change  func()
	changed bool
	answer  *strings.Reader
}

func (reader *changingAnswer) Read(buffer []byte) (int, error) {
	if !reader.changed {
		reader.changed = true
		reader.change()
	}
	return reader.answer.Read(buffer)
}
