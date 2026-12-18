//go:build integration

package migration_test

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/migrate"

	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
)

// connect opens the disposable database and drops what earlier runs left.
func connect(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), "DROP SCHEMA IF EXISTS baseveo_migrations CASCADE; DROP TABLE IF EXISTS public.migration_tests, public.late_tests")
	require.NoError(t, err)
	return pool
}

var (
	createFile = &fstest.MapFile{Data: []byte("CREATE TABLE public.migration_tests (id int)")}
	addFile    = &fstest.MapFile{Data: []byte("ALTER TABLE public.migration_tests ADD COLUMN name text")}
)

func tableExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var exists bool
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists))
	return exists
}

func TestPushAppliesOnlyWhatIsPending(t *testing.T) {
	pool := connect(t)
	first := fstest.MapFS{"20261204100000_create.sql": createFile}
	both := fstest.MapFS{"20261204100000_create.sql": createFile, "20261204110000_add.sql": addFile}
	pendingBefore, err := migration.Pending(t.Context(), pool, first)
	require.NoError(t, err)
	require.NoError(t, migration.Push(t.Context(), pool, first, pendingBefore))

	pendingAfter, err := migration.Pending(t.Context(), pool, both)
	require.NoError(t, err)
	require.NoError(t, migration.Push(t.Context(), pool, both, pendingAfter))

	assert.Equal(t, []migrate.Migration{{Version: "20261204100000_create.sql", Digest: migrate.Digest(createFile.Data)}}, pendingBefore)
	assert.Equal(t, []migrate.Migration{{Version: "20261204110000_add.sql", Digest: migrate.Digest(addFile.Data)}}, pendingAfter)
	var columns int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM information_schema.columns WHERE table_name = 'migration_tests'").Scan(&columns))
	assert.Equal(t, 2, columns)
}

func TestPushAppliesNothingWhenTheBatchChangedAfterItWasShown(t *testing.T) {
	tests := []struct {
		name    string
		change  func(t *testing.T, pool *pgxpool.Pool, files fstest.MapFS)
		message string
	}{
		{
			name: "a file was edited",
			change: func(_ *testing.T, _ *pgxpool.Pool, files fstest.MapFS) {
				files["20261204100000_create.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE public.migration_tests (id bigint)")}
			},
			message: "20261204100000_create.sql changed",
		},
		{
			name: "a migration was added",
			change: func(_ *testing.T, _ *pgxpool.Pool, files fstest.MapFS) {
				files["20261204120000_late.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE public.late_tests (id int)")}
			},
			message: "20261204120000_late.sql was not confirmed",
		},
		{
			name: "another push applied it meanwhile",
			change: func(t *testing.T, pool *pgxpool.Pool, files fstest.MapFS) {
				pending, err := migration.Pending(t.Context(), pool, files)
				require.NoError(t, err)
				require.NoError(t, migration.Push(t.Context(), pool, files, pending))
			},
			message: "20261204100000_create.sql is no longer pending",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := connect(t)
			files := fstest.MapFS{"20261204100000_create.sql": createFile}
			shown, err := migration.Pending(t.Context(), pool, files)
			require.NoError(t, err)
			test.change(t, pool, files)

			err = migration.Push(t.Context(), pool, files, shown)

			require.ErrorIs(t, err, migrate.ErrPlanChanged)
			require.ErrorContains(t, err, test.message)
			assert.False(t, tableExists(t, pool, "public.late_tests"))
		})
	}
}

func TestPendingRefusesAMigrationEditedAfterItWasApplied(t *testing.T) {
	pool := connect(t)
	files := fstest.MapFS{"20261204100000_create.sql": createFile}
	pending, err := migration.Pending(t.Context(), pool, files)
	require.NoError(t, err)
	require.NoError(t, migration.Push(t.Context(), pool, files, pending))
	files["20261204100000_create.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE public.migration_tests (id bigint)")}
	files["20261204110000_add.sql"] = addFile

	_, err = migration.Pending(t.Context(), pool, files)

	require.ErrorIs(t, err, migrate.ErrChanged)
	require.ErrorContains(t, err, "20261204100000_create.sql")
	require.ErrorContains(t, err, "new migration")
}

// The stack's database user is named baseveo, like the services' internal schema: with the
// default search_path ("$user", public), an unqualified CREATE TABLE would land in that schema.
func TestUnqualifiedTablesLandInTheExposedSchema(t *testing.T) {
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	setup, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(setup.Close)
	var user string
	require.NoError(t, setup.QueryRow(t.Context(), "SELECT current_user").Scan(&user))
	_, err = setup.Exec(t.Context(), "DROP SCHEMA IF EXISTS baseveo_migrations CASCADE; DROP TABLE IF EXISTS public.landing_tests; CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{user}.Sanitize())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := setup.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{user}.Sanitize()+" CASCADE; DROP TABLE IF EXISTS public.landing_tests")
		assert.NoError(t, err)
	})
	poolConfig, err := project.PoolConfig(url, "public")
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(t.Context(), poolConfig)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	files := fstest.MapFS{"20261205100000_landing.sql": {Data: []byte("CREATE TABLE landing_tests (id int)")}}
	pending, err := migration.Pending(t.Context(), pool, files)
	require.NoError(t, err)
	err = migration.Push(t.Context(), pool, files, pending)

	require.NoError(t, err)
	var schema string
	require.NoError(t, setup.QueryRow(t.Context(), "SELECT relnamespace::regnamespace::text FROM pg_class WHERE relname = 'landing_tests'").Scan(&schema))
	assert.Equal(t, "public", schema)
}
