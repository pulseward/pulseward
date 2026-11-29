// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
)

// Needs the test database (internal/dbtest).
func TestMigrate(t *testing.T) {
	url := dbtest.URL(t)
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // registered first, so it runs after the reset cleanup below
	reset := func() {
		if _, err := pool.Exec(ctx, "DELETE FROM public.schema_migrations WHERE scope IN ('alpha', 'beta'); DROP TABLE IF EXISTS migrate_test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, pool, "alpha", fstest.MapFS{}); err != nil { // creates schema_migrations
		t.Fatal(err)
	}
	reset()
	t.Cleanup(reset)

	fsys := fstest.MapFS{
		"0001_a.sql": {Data: []byte("CREATE TABLE migrate_test (n int); INSERT INTO migrate_test VALUES (1);")},
		"0002_b.sql": {Data: []byte("INSERT INTO migrate_test VALUES (2);")},
	}
	count := func() int {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM migrate_test").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range 2 { // the second run must apply nothing
		if err := db.Migrate(ctx, pool, "alpha", fsys); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 2 {
		t.Fatalf("rows = %d, want 2 (each migration applied exactly once)", n)
	}

	// Same file name in another scope is a different migration.
	other := fstest.MapFS{"0002_b.sql": {Data: []byte("INSERT INTO migrate_test VALUES (3);")}}
	if err := db.Migrate(ctx, pool, "beta", other); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Fatalf("rows = %d, want 3 (scopes are independent)", n)
	}

	fsys["0003_bad.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO migrate_test VALUES (4); SELECT nope;")}
	if err := db.Migrate(ctx, pool, "alpha", fsys); err == nil {
		t.Fatal("broken migration succeeded")
	}
	if n := count(); n != 3 {
		t.Fatalf("rows = %d after failed migration, want 3 (rolled back)", n)
	}
}
