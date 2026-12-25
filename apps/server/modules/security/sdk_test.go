// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The bundled latest version is the SDK package's.
func TestSDKLatest(t *testing.T) {
	b, err := os.ReadFile("../../../../packages/security-sdk/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct{ Version string }
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Version != sdkLatest {
		t.Errorf("sdkLatest %s, package.json %s: bump both together", sdkLatest, pkg.Version)
	}
	for _, f := range sdkFeatures {
		if !semverRe.MatchString(f.Since) || semverLess(sdkLatest, f.Since) {
			t.Errorf("feature %q since %s", f.Feature, f.Since)
		}
	}
}

func TestSDKVersionHeader(t *testing.T) {
	for hdr, want := range map[string]string{
		"@pulseward/security/0.4.0":         "0.4.0",
		"@pulseward/security/1.20.3-beta.1": "1.20.3-beta.1",
		"":                                  "",
		"0.4.0":                             "",
		"@pulseward/security/":              "",
		"@pulseward/security/0.4":           "",
		"@pulseward/security/01.2.3":        "",
		"@pulseward/security/0.4.0 extra":   "",
		"@pulseward/security/0.4.0-" + strings.Repeat("a", 33): "",
		"@other/sdk/0.4.0": "",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(sdkHeader, hdr)
		if got := sdkVersion(r); got != want {
			t.Errorf("%q: %q, want %q", hdr, got, want)
		}
	}
	for _, c := range [][2]string{{"0.3.1", "0.4.0"}, {"0.9.9", "0.10.0"}, {"1.0.0-rc.1", "1.0.0"}, {"1.0.0-beta.1", "1.0.0-rc.1"}} {
		if !semverLess(c[0], c[1]) || semverLess(c[1], c[0]) {
			t.Errorf("%s < %s", c[0], c[1])
		}
	}
	if semverLess("0.4.0", "0.4.0") || semverLess("", "0.4.0") {
		t.Error("equal or empty compares less")
	}
}

func TestSDKThrottle(t *testing.T) {
	var s sdkSeen
	now := time.Now()
	if !s.due("p 1", now) || s.due("p 1", now.Add(30*time.Second)) || !s.due("p 2", now) || !s.due("p 1", now.Add(61*time.Second)) {
		t.Error("throttle")
	}
}

// Versions from the policy fetch and event batches show in the coverage answer (outdated with the
// missing features) and the overview; writes are throttled, other tenants see nothing.
func TestSDKVersions(t *testing.T) {
	e := newEnv(t)
	a, b := e.project("", ""), e.project("", "")
	fetch := func(p proj, v string) {
		code, _, body := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + p.key, sdkHeader: v}, nil)
		if code != 200 {
			t.Fatalf("policy: %d %s", code, body)
		}
	}
	type cov struct {
		Projects []struct {
			Project string
			SDK     *sdkStatus
		}
	}
	sdkOf := func(p proj, user string) *sdkStatus {
		for _, x := range get[cov](e, p.api("/coverage"), user).Projects {
			if x.Project == p.slug {
				return x.SDK
			}
		}
		t.Fatalf("project %s missing", p.slug)
		return nil
	}

	fetch(a, "@pulseward/security/0.3.1")
	fetch(a, "garbage") // ignored
	s := sdkOf(a, a.owner)
	if s == nil || len(s.Versions) != 1 || s.Versions[0].Version != "0.3.1" || s.Running != "0.3.1" || !s.Outdated || s.Latest != sdkLatest || len(s.Missing) != len(sdkFeatures) {
		t.Fatalf("a: %+v", s)
	}
	type ov struct{ SDK []outdatedSDK }
	if o := get[ov](e, a.api("/overview"), a.owner); len(o.SDK) != 1 || o.SDK[0].Project != a.slug || !o.SDK[0].Outdated {
		t.Errorf("overview: %+v", o)
	}

	// Throttled: a second sighting within the minute writes nothing.
	ctx := context.Background()
	old := time.Now().Add(-time.Hour)
	if _, err := e.pool.Exec(ctx, `UPDATE security.sdk_versions SET last_seen = $2 WHERE project_id = $1`, a.id, old); err != nil {
		t.Fatal(err)
	}
	fetch(a, "@pulseward/security/0.3.1")
	var last time.Time
	_ = e.pool.QueryRow(ctx, `SELECT last_seen FROM security.sdk_versions WHERE project_id = $1`, a.id).Scan(&last)
	if !last.Before(old.Add(time.Second)) {
		t.Errorf("written within the throttle: %v", last)
	}

	// Rolling out: the latest reports while the old version still does, then the old one is silent.
	if s.Current != "" || s.ClearsAt != nil {
		t.Errorf("before the update: %+v", s)
	}
	fetch(a, sdkPrefix+sdkLatest)
	oldSeen := func(ago string) {
		if _, err := e.pool.Exec(ctx, `UPDATE security.sdk_versions SET last_seen = now() - $2::interval WHERE project_id = $1 AND version = '0.3.1'`, a.id, ago); err != nil {
			t.Fatal(err)
		}
	}
	oldSeen("2 minutes")
	if s := sdkOf(a, a.owner); !s.Outdated || s.Running != "0.3.1" || s.Current != sdkLatest || s.ClearsAt != nil {
		t.Errorf("both report: %+v", s)
	}
	oldSeen("1 hour")
	if s := sdkOf(a, a.owner); !s.Outdated || s.Current != sdkLatest || s.ClearsAt == nil || time.Until(*s.ClearsAt).Round(time.Hour) != 23*time.Hour {
		t.Errorf("old one silent: %+v", s)
	}

	// Updated: the event batch reports the latest; the old version stopped a day before -> up to date.
	if _, err := e.pool.Exec(ctx, `UPDATE security.sdk_versions SET last_seen = now() - interval '2 days' WHERE project_id = $1 AND version = '0.3.1'`, a.id); err != nil {
		t.Fatal(err)
	}
	code, _, body := e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + a.key, sdkHeader: sdkPrefix + sdkLatest},
		map[string]any{"events": []any{ev("auth.signup", nil)}})
	if code != 200 {
		t.Fatalf("events: %d %s", code, body)
	}
	s = sdkOf(a, a.owner)
	if s == nil || len(s.Versions) != 2 || s.Versions[0].Version != sdkLatest || s.Running != sdkLatest || s.Outdated || len(s.Missing) != 0 {
		t.Errorf("after update: %+v", s)
	}
	if o := get[ov](e, a.api("/overview"), a.owner); len(o.SDK) != 0 {
		t.Errorf("overview after update: %+v", o)
	}

	// Tenant isolation: b sent nothing (an HTTP integration without the SDK) and sees nothing of a.
	if s := sdkOf(b, b.owner); s != nil {
		t.Errorf("b: %+v", s)
	}
	if code, _, _ := e.do("GET", a.api("/coverage"), map[string]string{"X-Test-User": b.owner}, nil); code != 404 {
		t.Errorf("a's coverage as stranger: %d", code)
	}

	// Capped distinct versions per project.
	for i := range sdkMaxVersions + 5 {
		fetch(b, sdkPrefix+"0.1."+strconv.Itoa(i))
	}
	var n int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM security.sdk_versions WHERE project_id = $1`, b.id).Scan(&n)
	if n != sdkMaxVersions {
		t.Errorf("versions stored: %d, cap %d", n, sdkMaxVersions)
	}
}
