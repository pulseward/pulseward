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

	"github.com/pulseward/pulseward/apps/server/internal/db"
)

// URL is the test database's URL; it skips the test when DATABASE_URL is unset.
func URL(t testing.TB) string {
	t.Helper()
	raw := os.Getenv("DATABASE_URL")
	if raw == "" {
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
