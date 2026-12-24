// SPDX-License-Identifier: AGPL-3.0-only

// Package dbtest gives tests their Postgres database: the database of DATABASE_URL with "_test"
// appended, created on first use, so tests never touch the app's own data. Tests skip without
// DATABASE_URL. Packages share it, so run them one at a time (go test -p 1).
package dbtest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/internal/db"
)

// URL is the test database's URL; it skips the test when DATABASE_URL is unset.
func URL(t testing.TB) string {
	t.Helper()
	raw := os.Getenv("DATABASE_URL")
	if raw == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("DATABASE_URL not set: CI would skip every database test")
		}
		t.Skip("DATABASE_URL not set")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || strings.Trim(u.Path, "/") == "" {
		t.Fatal("DATABASE_URL must be a postgres:// URL naming a database")
	}
	u.Path = "/" + strings.Trim(u.Path, "/") + "_test"
	if _, err := db.Create(context.Background(), u.String()); err != nil {
		t.Fatal(err)
	}
	return u.String()
}

// Reset drops every schema the migrations created and forgets their migrations, so the next
// Migrate starts clean. Dropping only some (DROP SCHEMA tenancy CASCADE) would silently strip the
// foreign keys of the other modules' tables and leave their rows orphaned for later packages.
func Reset(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if err := db.Migrate(ctx, pool, "dbtest_reset", fstest.MapFS{}); err != nil { // creates schema_migrations
		t.Fatal(err)
	}
	rows, _ := pool.Query(ctx, `SELECT DISTINCT scope FROM public.schema_migrations`)
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range scopes {
		if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+pgx.Identifier{s}.Sanitize()+` CASCADE`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.schema_migrations`); err != nil {
		t.Fatal(err)
	}
}
