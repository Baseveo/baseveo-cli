package stack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ApplicationSchemas resolves literal names before pg_dump, which otherwise treats
// --schema as a pattern. Extensions installed into public share it with app tables.
func ApplicationSchemas(ctx context.Context, pool *pgxpool.Pool, requested []string) ([]string, error) {
	rows, err := pool.Query(ctx, `
 SELECT n.nspname FROM pg_catalog.pg_namespace n
 WHERE n.nspname NOT IN ('auth','storage','realtime','rest','baseveo','baseveo_guard',
 'baseveo_migrations','baseveo_studio','baseveo_functions','information_schema','cron')
 AND left(n.nspname,3) <> 'pg_'
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_extension e
   WHERE e.extnamespace=n.oid AND n.nspname <> 'public')
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d
   WHERE d.classid='pg_catalog.pg_namespace'::regclass AND d.objid=n.oid
     AND d.deptype='e')
 ORDER BY n.nspname`)
	if err != nil {
		return nil, fmt.Errorf("list application schemas: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read application schemas: %w", err)
	}
	if len(requested) == 0 {
		return names, nil
	}
	for _, name := range requested {
		if !slices.Contains(names, name) {
			return nil, fmt.Errorf("%q is not an application schema", name)
		}
	}
	return requested, nil
}

// DumpOptions selects the application schemas returned by ApplicationSchemas.
type DumpOptions struct {
	Schemas  []string
	DataOnly bool
}

// Dump uses the API password already present inside the Postgres container.
// Only the fixed script is interpreted by sh. The schema names are separate arguments.
func (stack *Stack) Dump(ctx context.Context, options DumpOptions) ([]byte, error) {
	if len(options.Schemas) == 0 {
		return nil, errors.New("no application schemas to dump")
	}
	arguments := []string{"exec", "-T", "postgres", "sh", "-ec", `export PGPASSWORD="$API_DB_PASSWORD"; exec pg_dump "$@"`, "pg_dump", "--username", "baseveo_api", "--dbname", "baseveo", "--no-owner"}
	for _, schema := range options.Schemas {
		arguments = append(arguments, "--schema", pgx.Identifier{schema}.Sanitize())
	}
	if options.DataOnly {
		arguments = append(arguments, "--data-only", "--column-inserts")
	} else {
		arguments = append(arguments, "--schema-only")
	}
	output, err := stack.docker.Capture(ctx, stack.compose(arguments...)...)
	if err != nil {
		return nil, fmt.Errorf("dump the database: %w", err)
	}
	output = withoutMetaCommands(output)
	// With explicit --schema, pg_dump creates public even on a fresh database.
	if !options.DataOnly && slices.Contains(options.Schemas, "public") {
		output = bytes.Replace(output, []byte("\nCREATE SCHEMA public;\n"), []byte("\nCREATE SCHEMA IF NOT EXISTS public;\n"), 1)
	}
	return output, nil
}

// Strip only pg_dump's outer pair. Lines inside values or function bodies
// can look like psql commands and must survive the round trip.
func withoutMetaCommands(dump []byte) []byte {
	start := bytes.Index(dump, []byte(`\restrict `))
	if start < 0 {
		return dump
	}
	opening, body, ok := bytes.Cut(dump[start:], []byte("\n"))
	if !ok {
		return dump
	}
	closing := append([]byte(`\unrestrict `), opening[len(`\restrict `):]...)
	end := bytes.LastIndex(body, closing)
	if end < 0 || (end > 0 && body[end-1] != '\n') || len(bytes.TrimSpace(body[end+len(closing):])) != 0 {
		return dump
	}
	return append(dump[:start], body[:end]...)
}
