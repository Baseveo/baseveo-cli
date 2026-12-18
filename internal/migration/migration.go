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

// Pending lists the migrations in files that the database has not applied yet, with the digest
// of each: the batch db push shows, then passes to Push. It writes nothing. A migration whose
// file changed after it was applied is refused here, before any question: the same diagnostic
// for a local or remote push, a dry run or --yes.
func Pending(ctx context.Context, pool *pgxpool.Pool, files fs.FS) ([]migrate.Migration, error) {
	entries, err := migrate.Status(ctx, pool, migrate.Plan{Schema: Schema, Files: files})
	if err != nil {
		return nil, err
	}
	var pending []migrate.Migration
	var changed []string
	for _, entry := range entries {
		switch entry.State {
		case migrate.StatePending:
			pending = append(pending, migrate.Migration{Version: entry.Version, Digest: entry.Digest})
		case migrate.StateChanged:
			changed = append(changed, entry.Version)
		}
	}
	if len(changed) > 0 {
		return nil, fmt.Errorf("%w: %s: put the applied content back and write the change in a new migration",
			migrate.ErrChanged, strings.Join(changed, ", "))
	}
	return pending, nil
}

// Push applies the confirmed batch, all in one transaction, and only if it is still exactly
// what is pending: a file edited or added, or a migration applied by someone else since Pending,
// returns migrate.ErrPlanChanged and applies nothing. It never runs roles.sql: the server
// installs the roles and the baseveo.* helpers, and an older copy of them here would replace the
// server's own (the local stack's services install them at start).
func Push(ctx context.Context, pool *pgxpool.Pool, files fs.FS, confirmed []migrate.Migration) error {
	if confirmed == nil {
		// A nil Expected would skip the check: an empty batch expects nothing pending.
		confirmed = []migrate.Migration{}
	}
	return migrate.Run(ctx, pool, migrate.Plan{Schema: Schema, Files: files, Expected: confirmed})
}

var (
	// ErrSuperuser reports a remote connection as a superuser, which the server's guard trusts.
	ErrSuperuser = errors.New("the database user is a superuser, which can change the server's internal objects: " +
		"connect as baseveo_api")
	// ErrActsAsPlatform reports a remote connection that can act as baseveo_platform.
	ErrActsAsPlatform = errors.New("the database user can act as baseveo_platform, which owns the server's internal objects: " +
		"connect as baseveo_api")
	// ErrUnprotectedServer reports a server that does not protect its internal objects yet.
	ErrUnprotectedServer = errors.New("this server does not protect its internal objects (baseveo_platform and the baseveo_guard " +
		"event triggers): upgrade it with the users script of its Baseveo release before pushing")
)

// Target describes what the user of a remote connection can reach.
type Target struct {
	// Superuser is true for a superuser, whom the guard lets change anything.
	Superuser bool
	// ActsAsPlatform is true for a member of baseveo_platform.
	ActsAsPlatform bool
	// Protected is true when baseveo_platform owns the baseveo schema and both guard event
	// triggers fire for every session.
	Protected bool
}

// Check refuses a target where the project's migrations could change the server's internal
// objects. Nothing skips it: neither --yes nor --dry-run.
func (target Target) Check() error {
	switch {
	case target.Superuser:
		return ErrSuperuser
	case target.ActsAsPlatform:
		return ErrActsAsPlatform
	case !target.Protected:
		return ErrUnprotectedServer
	}
	return nil
}

// CheckTarget reads the remote connection's Target and checks it, before anything is written.
func CheckTarget(ctx context.Context, pool *pgxpool.Pool) error {
	var target Target
	err := pool.QueryRow(ctx, `
		SELECT login.rolsuper,
		       coalesce(pg_has_role(current_user,
		                            (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'baseveo_platform'), 'MEMBER'), false),
		       EXISTS (SELECT FROM pg_catalog.pg_namespace AS namespace
		               JOIN pg_catalog.pg_roles AS owner ON owner.oid = namespace.nspowner
		               WHERE namespace.nspname = 'baseveo' AND owner.rolname = 'baseveo_platform')
		       AND (SELECT count(*) FROM pg_catalog.pg_event_trigger
		            WHERE evtname IN ('baseveo_guard_ddl', 'baseveo_guard_drop') AND evtenabled = 'A') = 2
		FROM pg_catalog.pg_roles AS login WHERE login.rolname = current_user`,
	).Scan(&target.Superuser, &target.ActsAsPlatform, &target.Protected)
	if err != nil {
		return fmt.Errorf("check what the database user can change: %w", err)
	}
	return target.Check()
}
