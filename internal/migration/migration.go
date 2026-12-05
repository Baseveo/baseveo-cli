// Package migration creates and applies a project's own SQL migrations.
package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/baseveo/baseveo-go/migrate"
)

// Schema holds the record of the project's applied migrations, apart from the services' own.
const Schema = "baseveo_migrations"

// ErrInvalidName reports a migration name that would make an awkward file name.
var ErrInvalidName = errors.New("migration names use lowercase letters, digits and underscores, such as create_todos")

var namePattern = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)

// FileName names a new migration after its creation time, so files sort in the order they
// were written: 20261204153000_create_todos.sql.
func FileName(now time.Time, name string) (string, error) {
	name = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	if !namePattern.MatchString(name) {
		return "", ErrInvalidName
	}
	return now.UTC().Format("20060102150405") + "_" + name + ".sql", nil
}

// Template is the content of a new migration.
const Template = `-- Write the schema change here. It runs once, in one transaction with the other pending
-- migrations. Tables exposed through the API need grants and row level security, for example:
--
-- CREATE TABLE public.todos (
--     id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
--     owner uuid NOT NULL DEFAULT baseveo.user_id(),
--     title text NOT NULL
-- );
-- ALTER TABLE public.todos ENABLE ROW LEVEL SECURITY;
-- GRANT SELECT, INSERT, UPDATE, DELETE ON public.todos TO authenticated;
-- CREATE POLICY own_todos ON public.todos
--     USING (owner = baseveo.user_id()) WITH CHECK (owner = baseveo.user_id());
`

// Pending lists the migrations in files that the database has not applied yet.
func Pending(ctx context.Context, pool *pgxpool.Pool, files fs.FS) ([]string, error) {
	versions, err := migrate.Versions(migrate.Plan{Schema: Schema, Files: files})
	if err != nil {
		return nil, err
	}
	var exists bool
	err = pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", Schema+".schema_migrations").Scan(&exists)
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	if !exists {
		return versions, nil
	}
	rows, err := pool.Query(ctx, "SELECT version FROM "+Schema+".schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	applied := map[string]bool{}
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read applied migrations: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	var pending []string
	for _, version := range versions {
		if !applied[version] {
			pending = append(pending, version)
		}
	}
	return pending, nil
}

// Push applies the pending migrations in files, all in one transaction.
func Push(ctx context.Context, pool *pgxpool.Pool, files fs.FS) error {
	return migrate.Run(ctx, pool, migrate.Plan{
		Schema: Schema,
		Files:  files,
		// Project migrations grant to anon, authenticated and service_role: they must exist.
		EnsureRoles: true,
	})
}
