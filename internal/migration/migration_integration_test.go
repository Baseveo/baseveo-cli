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

	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
)

func TestPushAppliesOnlyWhatIsPending(t *testing.T) {
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), "DROP SCHEMA IF EXISTS baseveo_migrations CASCADE; DROP TABLE IF EXISTS public.migration_tests")
	require.NoError(t, err)
	first := fstest.MapFS{"20261204100000_create.sql": {Data: []byte("CREATE TABLE public.migration_tests (id int)")}}
	both := fstest.MapFS{
		"20261204100000_create.sql": first["20261204100000_create.sql"],
		"20261204110000_add.sql":    {Data: []byte("ALTER TABLE public.migration_tests ADD COLUMN name text")},
	}
	pendingBefore, err := migration.Pending(t.Context(), pool, first)
	require.NoError(t, err)
	require.NoError(t, migration.Push(t.Context(), pool, first))

	pendingAfter, err := migration.Pending(t.Context(), pool, both)
	require.NoError(t, err)
	require.NoError(t, migration.Push(t.Context(), pool, both))

	assert.Equal(t, []string{"20261204100000_create.sql"}, pendingBefore)
	assert.Equal(t, []string{"20261204110000_add.sql"}, pendingAfter)
	var columns int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM information_schema.columns WHERE table_name = 'migration_tests'").Scan(&columns))
	assert.Equal(t, 2, columns)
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

	err = migration.Push(t.Context(), pool, fstest.MapFS{"20261205100000_landing.sql": {Data: []byte("CREATE TABLE landing_tests (id int)")}})

	require.NoError(t, err)
	var schema string
	require.NoError(t, setup.QueryRow(t.Context(), "SELECT relnamespace::regnamespace::text FROM pg_class WHERE relname = 'landing_tests'").Scan(&schema))
	assert.Equal(t, "public", schema)
}
