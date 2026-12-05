//go:build integration

package typegen_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/typegen"
)

// connect opens the disposable database named by BASEVEO_CLI_TEST_DATABASE_URL.
func connect(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestReadDescribesTablesViewsArraysEnumsAndDomains(t *testing.T) {
	pool := connect(t)
	_, err := pool.Exec(t.Context(), `
		DROP SCHEMA IF EXISTS typegen_tests CASCADE;
		CREATE SCHEMA typegen_tests;
		CREATE TYPE typegen_tests.mood AS ENUM ('happy', 'sad');
		CREATE DOMAIN typegen_tests.positive AS integer CHECK (VALUE > 0);
		CREATE TABLE typegen_tests.people (
			id bigint PRIMARY KEY,
			nickname text,
			moods typegen_tests.mood[] NOT NULL,
			age typegen_tests.positive NOT NULL,
			dropped text
		);
		ALTER TABLE typegen_tests.people DROP COLUMN dropped;
		CREATE VIEW typegen_tests.adults AS SELECT id FROM typegen_tests.people WHERE age >= 18`)
	require.NoError(t, err)

	relations, err := typegen.Read(t.Context(), pool, "typegen_tests")

	require.NoError(t, err)
	assert.Equal(t, []typegen.Relation{
		{Name: "adults", IsView: true, Columns: []typegen.Column{
			{Name: "id", TypeName: "int8", EnumValues: []string{}, Nullable: true},
		}},
		{Name: "people", Columns: []typegen.Column{
			{Name: "id", TypeName: "int8", EnumValues: []string{}},
			{Name: "nickname", TypeName: "text", EnumValues: []string{}, Nullable: true},
			{Name: "moods", TypeName: "mood", IsArray: true, EnumValues: []string{"happy", "sad"}},
			{Name: "age", TypeName: "int4", EnumValues: []string{}},
		}},
	}, relations)
}
