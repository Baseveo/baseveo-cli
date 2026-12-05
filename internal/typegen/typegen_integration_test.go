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

func TestReadFunctionsDescribesArgumentsAndResults(t *testing.T) {
	pool := connect(t)
	_, err := pool.Exec(t.Context(), `
		DROP SCHEMA IF EXISTS typegen_functions CASCADE;
		CREATE SCHEMA typegen_functions;
		CREATE DOMAIN typegen_functions.positive AS integer CHECK (VALUE > 0);
		CREATE TABLE typegen_functions.todos (id bigint PRIMARY KEY, title text NOT NULL);
		CREATE FUNCTION typegen_functions.add_todo(title text, due date DEFAULT NULL) RETURNS typegen_functions.todos
			LANGUAGE sql AS $$ INSERT INTO typegen_functions.todos VALUES (1, title) RETURNING * $$;
		CREATE FUNCTION typegen_functions.double(value typegen_functions.positive) RETURNS integer
			LANGUAGE sql AS $$ SELECT value * 2 $$;
		CREATE FUNCTION typegen_functions.nothing() RETURNS void LANGUAGE sql AS $$ SELECT $$;
		CREATE FUNCTION typegen_functions.split(whole text, OUT head text, OUT tail text[])
			LANGUAGE sql AS $$ SELECT whole, ARRAY[whole] $$;
		CREATE FUNCTION typegen_functions.titles() RETURNS TABLE (title text)
			LANGUAGE sql AS $$ SELECT title FROM typegen_functions.todos $$;
		CREATE FUNCTION typegen_functions.unnamed(integer) RETURNS integer LANGUAGE sql AS $$ SELECT 1 $$;
		CREATE FUNCTION typegen_functions.spread(VARIADIC numbers integer[]) RETURNS integer LANGUAGE sql AS $$ SELECT 1 $$;
		CREATE FUNCTION typegen_functions.touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE PROCEDURE typegen_functions.tidy() LANGUAGE sql AS $$ SELECT $$`)
	require.NoError(t, err)

	functions, err := typegen.ReadFunctions(t.Context(), pool, "typegen_functions")

	require.NoError(t, err)
	none := []string{}
	assert.Equal(t, []typegen.Function{
		{Name: "add_todo", Arguments: []typegen.Argument{
			{Column: typegen.Column{Name: "title", TypeName: "text", EnumValues: none}},
			{Column: typegen.Column{Name: "due", TypeName: "date", EnumValues: none}, Optional: true},
		}, Result: typegen.Result{Kind: typegen.ReturnRow, Relation: "todos"}},
		{Name: "double", Arguments: []typegen.Argument{
			{Column: typegen.Column{Name: "value", TypeName: "int4", EnumValues: none}},
		}, Result: typegen.Result{Kind: typegen.ReturnScalar, Scalar: typegen.Column{TypeName: "int4", EnumValues: none, Nullable: true}}},
		{Name: "nothing", Result: typegen.Result{Kind: typegen.ReturnVoid}},
		{Name: "split", Arguments: []typegen.Argument{
			{Column: typegen.Column{Name: "whole", TypeName: "text", EnumValues: none}},
		}, Result: typegen.Result{Kind: typegen.ReturnRecord, Fields: []typegen.Column{
			{Name: "head", TypeName: "text", EnumValues: none, Nullable: true},
			{Name: "tail", TypeName: "text", IsArray: true, EnumValues: none, Nullable: true},
		}}},
		{Name: "titles", ReturnsSet: true, Result: typegen.Result{
			Kind: typegen.ReturnScalar, Scalar: typegen.Column{TypeName: "text", EnumValues: none, Nullable: true},
		}},
	}, functions)
}
