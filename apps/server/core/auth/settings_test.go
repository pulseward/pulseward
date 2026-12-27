// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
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
	admin.must(200, `{"instanceName":{"value":"Pulseward","updatedAt":null,"updatedBy":null},"settings":[]}`, "GET", path, nil)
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

type configurable struct{ settings []*kernel.Setting }

func (configurable) Info() kernel.Info                { return kernel.Info{ID: "demo", Label: "Demo"} }
func (configurable) Migrations() fs.FS                { return nil }
func (configurable) Permissions() []kernel.Permission { return nil }
func (configurable) Register(*kernel.Router) error    { return nil }
func (c configurable) Settings() []*kernel.Setting    { return c.settings }

func TestModuleSettings(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	t.Setenv("PULSEWARD_TEST_LOCKED", "7")
	days := kernel.NewSetting("demo.retention_days", "Demo", "PULSEWARD_TEST_DAYS", 30, 1, 365)
	ip := kernel.NewSwitch("demo.store_ip", "Demo", "PULSEWARD_TEST_IP")
	locked := kernel.NewSetting("demo.locked", "Demo", "PULSEWARD_TEST_LOCKED", 30, 1, 365)
	e.mod.SetCatalog(kernel.NewRegistry(), []kernel.Module{configurable{[]*kernel.Setting{days, ip, locked}}})
	admin := e.setupAdmin()
	u := e.register("ann")
	const path = "/api/v1/auth/admin/settings"
	put := func(v map[string]any) map[string]any { return map[string]any{"settings": v} }
	u.must(404, "not_found", "PUT", path, put(map[string]any{"demo.retention_days": 1}))

	for _, bad := range []map[string]any{{"demo.retention_days": 0}, {"demo.retention_days": 366}, {"demo.retention_days": 1.5}, {"demo.retention_days": true},
		{"demo.store_ip": 0}, {"demo.locked": 9}, {"demo.nope": 1}, {"instance_name": "x"},
		{"demo.store_ip": false, "demo.retention_days": 0}} { // one bad value: nothing is saved
		admin.must(422, `"code":"invalid"`, "PUT", path, put(bad))
	}
	if days.Get() != 30 || !ip.On() || locked.Get() != 7 {
		t.Fatalf("after refused changes: %d %v %d", days.Get(), ip.On(), locked.Get())
	}
	admin.must(200, `"env":"PULSEWARD_TEST_LOCKED"`, "PUT", path, put(map[string]any{"demo.retention_days": 90, "demo.store_ip": false}))
	if days.Get() != 90 || ip.On() {
		t.Fatalf("saved: %d %v", days.Get(), ip.On())
	}

	// Another instance, or this one after a restart, reads the same values.
	days.Set(30)
	ip.Set(1)
	if err := e.mod.LoadSettings(t.Context()); err != nil || days.Get() != 90 || ip.On() || locked.Get() != 7 {
		t.Fatalf("loaded: %d %v %d %v", days.Get(), ip.On(), locked.Get(), err)
	}

	// A session that signed in long ago has to confirm it is its user.
	if _, err := e.pool.Exec(t.Context(), `UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`); err != nil {
		t.Fatal(err)
	}
	admin.must(403, "reauth_required", "PUT", path, put(map[string]any{"demo.retention_days": 1}))
	admin.must(200, "ok", "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	admin.must(200, `"updatedBy":"Admin"`, "PUT", path, put(map[string]any{"demo.retention_days": nil}))
	if days.Get() != 30 {
		t.Fatalf("reset: %d, want the default", days.Get())
	}
	last := e.audit.events[len(e.audit.events)-1]
	if last.Action != "auth.settings.updated" || last.Meta["old"].(map[string]any)["demo.retention_days"] != 90 {
		t.Fatalf("audit = %+v", last)
	}
}
