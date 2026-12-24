// SPDX-License-Identifier: AGPL-3.0-only

// Package db owns the Postgres pool and the migration runner.
package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// defaultMaxConns replaces pgx's default (max(4, CPUs)), which every module's ingest, background
// work and dashboard queries share. Postgres allows 100 connections by default: room for 3 instances.
const defaultMaxConns = 25

// Open connects the pool. pool_max_conns in the URL overrides defaultMaxConns.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = defaultMaxConns
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC" // casts between date and timestamptz mean UTC days
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Create creates the database named in url unless it exists (via the "postgres" maintenance
// database) and reports whether it did. Only the explicit migrate command calls it: the server
// itself fails on a missing database, so a mistyped URL never starts on a new, empty one.
func Create(ctx context.Context, url string) (bool, error) {
	cfg, err := pgxpool.ParseConfig(url) // pgxpool, not pgx: it strips pool_* params from the URL
	if err != nil {
		return false, fmt.Errorf("create database: %w", err)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err == nil {
		return false, conn.Close(ctx)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "3D000" { // invalid_catalog_name
		return false, fmt.Errorf("connect database: %w", err)
	}
	admin := cfg.ConnConfig.Copy()
	admin.Database = "postgres"
	conn, err = pgx.ConnectConfig(ctx, admin)
	if err != nil {
		return false, fmt.Errorf("connect maintenance database: %w", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()); err != nil {
		return false, fmt.Errorf("create database: %w", err)
	}
	return true, nil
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
