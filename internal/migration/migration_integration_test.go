//go:build integration

package migration_test

import (
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/migration"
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
