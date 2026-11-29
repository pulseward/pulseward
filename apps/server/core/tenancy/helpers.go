// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

var (
	slugRe = regexp.MustCompile(`^[a-z0-9-]{2,40}$`)
	uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

	// Org slugs that collide with top-level dashboard routes.
	reservedOrgSlugs = map[string]bool{
		"login": true, "setup": true, "register": true, "reset-password": true, "forgot-password": true, "verify-email": true,
		"account": true, "new": true,
		"invite": true, "api": true, "ingest": true, "assets": true, "healthz": true, "readyz": true, "settings": true,
		"status": true, // public status pages (uptime)
	}
	// Project slugs that collide with dashboard routes under /:org (product modules are added from
	// SetModules; the planned ones are listed so slugs stay free before their module lands; ip and
	// user are the core entity pages).
	reservedProjectSlugs = map[string]bool{"settings": true, "connect": true, "inbox": true, "ip": true, "user": true, "errors": true, "observe": true, "security": true, "uptime": true}

	errNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Not found, or you have no access.")
)

func isUUID(s string) bool { return uuidRe.MatchString(s) }

func forbidden(msg string) *kernel.APIError {
	return kernel.Errorf(http.StatusForbidden, "forbidden", "%s", msg)
}

// slugError returns a validation message for slug, or "".
func slugError(slug string, reserved func(string) bool) string {
	switch {
	case slug == "":
		return "is required"
	case !slugRe.MatchString(slug):
		return "must be 2-40 lowercase letters, digits or hyphens"
	case reserved != nil && reserved(slug):
		return "is reserved"
	}
	return ""
}

// nameError validates a display name (already trimmed), or returns "".
func nameError(name string) string {
	switch {
	case name == "":
		return "is required"
	case utf8.RuneCountInString(name) > 100:
		return "must be at most 100 characters"
	}
	return ""
}

func principal(r *http.Request) kernel.Principal {
	p, _ := kernel.PrincipalFrom(r.Context())
	return p
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// notFound maps "no such row" errors to the API's 404.
func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, kernel.ErrNotFound) {
		return errNotFound
	}
	return err
}

func trim(s *string) {
	if s != nil {
		*s = strings.TrimSpace(*s)
	}
}

func validRole(r kernel.Role) bool { return r.Rank() >= 0 }
