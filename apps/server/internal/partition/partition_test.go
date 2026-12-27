// SPDX-License-Identifier: AGPL-3.0-only

package partition

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
)

func TestName(t *testing.T) {
	if got := Name("logs", time.Date(2026, 3, 7, 0, 0, 0, 0, time.UTC)); got != "logs_p20260307" {
		t.Fatal(got)
	}
}

// Needs the test database (internal/dbtest).
func TestEnsureDrop(t *testing.T) {
	url := dbtest.URL(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	drop := func() { _, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS partition_test CASCADE") }
	drop()
	t.Cleanup(drop)
	if _, err := pool.Exec(ctx, `CREATE SCHEMA partition_test;
		CREATE TABLE partition_test.a (t timestamptz NOT NULL) PARTITION BY RANGE (t)`); err != nil {
		t.Fatal(err)
	}
	s := Set{Schema: "partition_test", Tables: []string{"a"}, Lock: 1}
	d0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if n, err := s.EnsureLocked(ctx, pool, d0, d0.AddDate(0, 0, 3)); err != nil || n != 4 {
		t.Fatalf("ensure %d %v", n, err)
	}
	if n, err := s.EnsureLocked(ctx, pool, d0, d0.AddDate(0, 0, 3)); err != nil || n != 0 {
		t.Fatalf("ensure again %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO partition_test.a VALUES ($1)", d0.AddDate(0, 0, 5)); !IsMissing(err) {
		t.Fatalf("missing partition: %v", err)
	}
	if n, err := s.DropLocked(ctx, pool, d0.AddDate(0, 0, 2)); err != nil || n != 2 {
		t.Fatalf("drop %d %v", n, err)
	}
	var have map[string]bool
	_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { have, err = s.Existing(ctx, tx); return err })
	if len(have) != 2 || !have["a_p20260303"] || !have["a_p20260304"] {
		t.Fatalf("after drop %v", have)
	}

	// A long query holds the parent: dropping gives up instead of making every insert wait behind it.
	reader, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Exec(ctx, "SELECT count(*) FROM partition_test.a"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DropLocked(ctx, pool, d0.AddDate(0, 0, 3)); err == nil {
		t.Fatalf("dropped %d while a query ran", n)
	}
	_ = reader.Rollback(ctx)

	// More days than one transaction handles, there and back.
	if n, err := s.EnsureLocked(ctx, pool, d0.AddDate(0, 0, -2*maxPerTx), d0.AddDate(0, 0, -1)); err != nil || n != 2*maxPerTx {
		t.Fatalf("ensure many %d %v", n, err)
	}
	if n, err := s.DropLocked(ctx, pool, d0); err != nil || n != 2*maxPerTx {
		t.Fatalf("drop many %d %v", n, err)
	}

	// Creating fails (as on a full disk): old partitions are dropped all the same.
	if _, err := pool.Exec(ctx, `CREATE TABLE partition_test.a_p20260305 (x int)`); err != nil {
		t.Fatal(err)
	}
	broken := Set{Schema: "partition_test", Tables: []string{"a", "missing"}, Lock: 1}
	rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_ = broken.Run(rctx, pool, slog.New(slog.DiscardHandler), time.Hour, func(time.Time) (time.Time, time.Time) { return d0.AddDate(0, 0, 3), d0.AddDate(0, 0, 6) })
	have = nil
	_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { have, err = s.Existing(ctx, tx); return err })
	if have["a_p20260303"] || !have["a_p20260304"] {
		t.Errorf("after a failed create: %v", have)
	}
}
