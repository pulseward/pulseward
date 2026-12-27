// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"strings"
	"testing"
)

func TestInstanceName(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	u := e.register("ann")
	const path = "/api/v1/auth/admin/settings"
	u.must(404, "not_found", "GET", path, nil)
	u.must(404, "not_found", "PUT", path, map[string]any{"instanceName": "Mine"})

	name := func(want string) {
		t.Helper()
		if got := e.mod.InstanceName(t.Context()); got != want {
			t.Errorf("instance name %q, want %q", got, want)
		}
	}
	name("Pulseward")
	admin.must(200, `{"instanceName":{"value":"Pulseward","updatedAt":null,"updatedBy":null}}`, "GET", path, nil)
	for _, bad := range []string{strings.Repeat("ä", 41), "two\nlines"} {
		admin.must(422, "instanceName", "PUT", path, map[string]any{"instanceName": bad})
	}
	admin.must(200, `"updatedBy":"Admin"`, "PUT", path, map[string]any{"instanceName": "  " + strings.Repeat("ä", 40) + " "})
	name(strings.Repeat("ä", 40))                        // at once, not after the cache expired
	admin.must(200, "ää", "PUT", path, map[string]any{}) // absent = unchanged
	admin.must(200, `"value":"Pulseward"`, "PUT", path, map[string]any{"instanceName": ""})
	name("Pulseward")

	changes := 0
	for _, a := range e.audit.events {
		if a.Action == "auth.settings.updated" {
			changes++
		}
	}
	if changes != 2 {
		t.Errorf("audited %d changes, want 2", changes)
	}
}
