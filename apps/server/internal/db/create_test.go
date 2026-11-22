package db

import (
	"context"
	"net/url"
	"os"
	"testing"
)

// Needs a server where the TEST_DATABASE_URL user may create databases.
func TestCreate(t *testing.T) {
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/pulseward_create_test"
	target := u.String()
	pool, err := Open(ctx, raw)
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
		got, err := Create(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("call %d: created = %v, want %v", i+1, got, want)
		}
	}
}
