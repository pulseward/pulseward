// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
)

// Needs a server where the DATABASE_URL user may create databases.
func TestCreate(t *testing.T) {
	raw := dbtest.URL(t)
	ctx := context.Background()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/pulseward_create_test"
	target := u.String()
	pool, err := db.Open(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // registered first, so it runs after drop
	drop := func() {
		if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS pulseward_create_test"); err != nil {
			t.Fatal(err)
		}
	}
	drop()
	t.Cleanup(drop)

	for i, want := range []bool{true, false} { // created, then already there
		got, err := db.Create(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("call %d: created = %v, want %v", i+1, got, want)
		}
	}
}
