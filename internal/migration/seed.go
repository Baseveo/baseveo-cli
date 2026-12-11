package migration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Seed runs the SQL of a seed file in one transaction: on an error, none of it stays.
func Seed(ctx context.Context, pool *pgxpool.Pool, sql string) error {
	transaction, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	// Without arguments, pgx sends the file as one simple query, so it may hold many statements.
	if _, err := transaction.Exec(ctx, sql); err != nil {
		return errors.Join(err, transaction.Rollback(ctx))
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}
