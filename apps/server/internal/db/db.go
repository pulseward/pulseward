// Package db owns the Postgres pool and the migration runner.
package db

import (
	"context"
	"fmt"
	"io/fs"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Arbitrary constant: the advisory lock key that serialises migrations across instances.
const migrateLockKey = 7_311_042

// Migrate applies every *.sql file in fsys not yet recorded for scope (a module ID) in
// public.schema_migrations, in name order, each in its own transaction.
// Forward-only: a migration is never edited after it has shipped, a new one is added instead.
// ponytail: no down migrations or checksums; add them (or switch to goose) when a rollback is ever needed.
func Migrate(ctx context.Context, pool *pgxpool.Pool, scope string, fsys fs.FS) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrateLockKey); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", migrateLockKey) //nolint:errcheck // released with the session anyway

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.schema_migrations (
		scope text NOT NULL,
		version text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now(),
		PRIMARY KEY (scope, version))`); err != nil {
		return err
	}
	rows, _ := conn.Query(ctx, "SELECT version FROM public.schema_migrations WHERE scope = $1", scope)
	applied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}

	files, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return err
	}
	slices.Sort(files)
	for _, name := range files {
		if slices.Contains(applied, name) {
			continue
		}
		sql, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			// No arguments: pgx uses the simple protocol, so a file may hold several statements.
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO public.schema_migrations (scope, version) VALUES ($1, $2)", scope, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s/%s: %w", scope, name, err)
		}
	}
	return nil
}
