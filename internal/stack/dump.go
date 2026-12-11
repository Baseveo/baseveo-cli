package stack

import (
	"bytes"
	"context"
	"fmt"
)

// DumpOptions chooses what Dump writes.
type DumpOptions struct {
	// Schemas to dump; the services' own schemas, such as auth and storage, are never listed by
	// the CLI, so users, their password hashes and file records stay out.
	Schemas []string
	// DataOnly writes the rows, as INSERT statements that db reset can load from the seed file,
	// instead of the schema.
	DataOnly bool
}

// databaseOwner is the user that owns the project's tables: the dump reads what it can read.
const databaseOwner = "baseveo_api"

// Dump runs pg_dump inside the stack's Postgres container, so the user needs no Postgres
// client of the right version. It connects over the container's socket, as the database owner
// rather than the superuser.
func (stack *Stack) Dump(ctx context.Context, options DumpOptions) ([]byte, error) {
	arguments := []string{"exec", "-T", "postgres", "pg_dump", "--username", databaseOwner, "--dbname", "baseveo", "--no-owner"}
	for _, schema := range options.Schemas {
		arguments = append(arguments, "--schema", schema)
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
	return withoutMetaCommands(output), nil
}

// withoutMetaCommands removes the \restrict and \unrestrict lines that pg_dump writes, as of
// Postgres 18: only psql understands them, and db push and db reset run SQL through the
// Postgres protocol, where they are syntax errors.
func withoutMetaCommands(dump []byte) []byte {
	var kept bytes.Buffer
	for line := range bytes.Lines(dump) {
		if bytes.HasPrefix(line, []byte(`\restrict `)) || bytes.HasPrefix(line, []byte(`\unrestrict `)) {
			continue
		}
		kept.Write(line)
	}
	return kept.Bytes()
}
