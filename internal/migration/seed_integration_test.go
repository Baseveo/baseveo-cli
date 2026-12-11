//go:build integration

package migration_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
)

// seedPool opens the test database with a fresh public.seed_tests table.
func seedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), "DROP TABLE IF EXISTS public.seed_tests; CREATE TABLE public.seed_tests (title text NOT NULL)")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DROP TABLE public.seed_tests")
		assert.NoError(t, err)
	})
	return pool
}

func TestSeedRunsEveryStatementOfTheFile(t *testing.T) {
	pool := seedPool(t)

	err := migration.Seed(t.Context(), pool, "INSERT INTO public.seed_tests VALUES ('milk');\nINSERT INTO public.seed_tests VALUES ('bread');\n")

	require.NoError(t, err)
	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_tests").Scan(&rows))
	assert.Equal(t, 2, rows)
}

func TestSeedKeepsNothingWhenAStatementFails(t *testing.T) {
	pool := seedPool(t)

	err := migration.Seed(t.Context(), pool, "INSERT INTO public.seed_tests VALUES ('milk');\nINSERT INTO public.seed_tests VALUES (NULL);\n")

	require.Error(t, err)
	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_tests").Scan(&rows))
	assert.Zero(t, rows)
}

func TestTheSeedTemplateLoadsAsIs(t *testing.T) {
	pool := seedPool(t)

	assert.NoError(t, migration.Seed(t.Context(), pool, project.SeedTemplate))
}
