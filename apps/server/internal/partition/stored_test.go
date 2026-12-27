// SPDX-License-Identifier: AGPL-3.0-only

package partition

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Two projects with very different row sizes share a table: each gets the size of its own rows, the
// sum matches the real size, and nothing needs ANALYZE.
func TestStoredBytes(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	drop := func() { _, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS stored_test CASCADE") }
	drop()
	t.Cleanup(drop)
	d0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `CREATE SCHEMA stored_test;
		CREATE TABLE stored_test.days (t timestamptz NOT NULL, project_id text NOT NULL, "Odd name" text) PARTITION BY RANGE (t);
		CREATE INDEX ON stored_test.days (project_id, t);
		CREATE TABLE stored_test.plain (project_id text NOT NULL, x text) WITH (autovacuum_enabled = false);
		CREATE TABLE stored_test.blobs (project_id text NOT NULL, x bytea);
		ALTER TABLE stored_test.blobs ALTER x SET STORAGE EXTERNAL`); err != nil {
		t.Fatal(err)
	}
	s := Set{Schema: "stored_test", Tables: []string{"days"}, Lock: 1}
	if _, err := s.EnsureLocked(ctx, pool, d0, d0.AddDate(0, 0, 3)); err != nil { // the last day stays empty
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO stored_test.days SELECT '2026-03-01T00:00:00Z'::timestamptz + (i % 3) * interval '1 day', 'small', 'x' FROM generate_series(1, 20000) i`,
		`INSERT INTO stored_test.days SELECT '2026-03-01T00:00:00Z'::timestamptz + (i % 3) * interval '1 day', 'big', repeat('x', 1500) FROM generate_series(1, 6000) i`,
		`INSERT INTO stored_test.plain VALUES ('small', NULL)`,
		`INSERT INTO stored_test.blobs SELECT 'small', convert_to(repeat('x', 100000), 'UTF8') FROM generate_series(1, 50)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	kinds := []Data{
		{Stored: kernel.Stored{Kind: "days"}, Table: "stored_test.days", Scope: "project_id = $1", Set: &s},
		{Stored: kernel.Stored{Kind: "plain"}, Table: "stored_test.plain", Scope: "project_id = $1", With: []Rows{{"stored_test.blobs", "project_id = $1"}}},
	}
	get := func(project string) []kernel.Stored {
		out, err := Stored(ctx, pool, kinds, project)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	real := func(table string) (n int64) {
		if err := pool.QueryRow(ctx, "SELECT sum(pg_total_relation_size(oid))::bigint FROM pg_class WHERE oid = $1::text::regclass OR oid IN (SELECT inhrelid FROM pg_inherits WHERE inhparent = $1::text::regclass)", table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	near := func(what string, got, want int64) {
		t.Logf("%s: estimated %d, real %d", what, got, want)
		if got < want*8/10 || got > want*12/10 {
			t.Errorf("%s = %d bytes, want about %d", what, got, want)
		}
	}
	small, big := get("small"), get("big")
	near("days of both projects", small[0].Bytes+big[0].Bytes, real("stored_test.days"))
	if small[0].Rows != 20000 || big[0].Rows != 6000 || big[0].Bytes < 3*small[0].Bytes {
		t.Errorf("days: small %+v, big %+v", small[0], big[0])
	}
	if small[1].Rows != 1 {
		t.Errorf("With rows counted: %+v", small[1])
	}
	near("blobs next to one row", small[1].Bytes, real("stored_test.blobs"))
	if none := get("none"); none[0].Bytes != 0 || none[1].Bytes != 0 {
		t.Errorf("no rows: %+v", none)
	}
}
