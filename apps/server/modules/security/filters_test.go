// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"strings"
	"testing"
	"time"
)

// Invalid filters answer 422 instead of matching rows without an IP (or nothing at all).
func TestFilterValidation(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	e.send(p, ev("auth.login.failed", map[string]any{"actor": map[string]any{"id": "u1"}}), // no IP
		ev("auth.login.failed", map[string]any{"ip": "192.0.2.20"}))
	owner := map[string]string{"X-Test-User": p.owner}
	for _, path := range []string{"/events?ip=nope", "/findings?ip=nope", "/events?severity=urgent", "/findings?severity=urgent", "/findings?rule=nope", "/events?outcome=failed,nope", "/findings?limit=0", "/findings?limit=51", "/events?type=" + strings.Repeat("a,", 50) + "a", "/events?id=nope"} {
		if code, _, body := e.do("GET", p.api(path), owner, nil); code != 422 {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	// A valid ip hash still filters; the response names the applied range.
	h, _ := e.mod.ipFilter("192.0.2.20")
	res := get[struct {
		Events   []eventJSON
		From, To string
	}](e, p.api("/events?ip="+h), p.owner)
	if len(res.Events) != 1 || res.From == "" || res.To == "" {
		t.Errorf("by hash: %+v", res)
	}
	// Type lists with prefixes and outcome lists: the overview's failed sign-ins and suspicious events.
	e.send(p, ev("api.key.invalid", map[string]any{"ip": "192.0.2.20"}), ev("access.denied", map[string]any{"ip": "192.0.2.20"}), ev("custom.x", nil))
	for q, want := range map[string]int{"type=auth.*,api.key.invalid&outcome=failed": 3, "type=auth.login.failed": 2, "outcome=failed,denied": 4, "type=access.*,custom.x": 2} {
		if n := len(get[struct{ Events []eventJSON }](e, p.api("/events?"+q), p.owner).Events); n != want {
			t.Errorf("%s: %d, want %d", q, n, want)
		}
	}
	// id: one event over the whole retention (not only the default 24 hours), never another org's.
	old := ev("auth.login.failed", map[string]any{"timestamp": time.Now().UTC().AddDate(0, 0, -3).Format(time.RFC3339Nano)})
	e.send(p, old)
	if evs := get[struct{ Events []eventJSON }](e, p.api("/events?id="+old["id"].(string)), p.owner).Events; len(evs) != 1 || evs[0].ID != old["id"] {
		t.Errorf("by id: %+v", evs)
	}
	other := e.project("", "")
	if evs := get[struct{ Events []eventJSON }](e, other.api("/events?id="+old["id"].(string)), other.owner).Events; len(evs) != 0 {
		t.Errorf("other org by id: %+v", evs)
	}
	if n := len(e.findings(p, "rule=brute_force_ip&severity=high")); n != 0 {
		t.Errorf("known rule: %d", n)
	}
	if rules := get[struct{ Rules []ruleInfo }](e, p.api("/detection-rules"), p.owner).Rules; len(rules) < len(sdkRules) {
		t.Errorf("catalog: %d", len(rules))
	}
}

// The actions search runs on the server: an IP matches its entries and containing ranges, an email
// the hashed account, other text the value or reason.
func TestActionsSearch(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	for _, a := range []map[string]any{
		{"type": "block", "kind": "ip", "value": "203.0.113.7", "reason": "scanner"},
		{"type": "block", "kind": "cidr", "value": "198.51.100.0/24", "reason": "range"},
		{"type": "step_up", "kind": "account", "value": "Someone@Example.com", "reason": "takeover"},
	} {
		e.post(p.papi("/actions"), p.owner, a)
	}
	for q, want := range map[string]int{"203.0.113.7": 1, "198.51.100.9": 1, "someone@example.com": 1, "scann": 1, "192.0.2.1": 0} {
		if n := len(get[struct{ Actions []actionJSON }](e, p.api("/actions?q="+q), p.owner).Actions); n != want {
			t.Errorf("q=%s: %d, want %d", q, n, want)
		}
	}
}

// The finding detail carries the rule's description and the raising project's mode; the overview
// the projects in enforce mode.
func TestFindingContext(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	var evs []map[string]any
	for range 20 {
		evs = append(evs, failedLogin("192.0.2.30", "x@example.com"))
	}
	e.send(p, evs...)
	list := e.findings(p, "rule=brute_force_ip")
	if len(list) != 1 {
		t.Fatalf("findings: %+v", list)
	}
	d := get[struct {
		Rule   struct{ Title, Description string }
		Policy struct {
			Mode      string
			AutoBlock bool
		}
	}](e, p.api("/findings/"+list[0].ID), p.owner)
	if d.Rule.Description == "" || d.Rule.Title == "" || d.Policy.Mode != "monitor" {
		t.Errorf("detail: %+v", d)
	}
	ov := get[struct {
		Enforce  []string
		Projects int
	}](e, p.api("/overview"), p.owner)
	if len(ov.Enforce) != 0 || ov.Projects != 1 {
		t.Errorf("overview: %+v", ov)
	}
	if code, _, body := e.do("PUT", p.papi("/policy"), map[string]string{"X-Test-User": p.owner}, map[string]any{"mode": "enforce", "rules": map[string]any{}, "autoBlockMinutes": 60, "blockCountries": []string{}}); code != 200 {
		t.Fatalf("policy: %d %s", code, body)
	}
	if ov := get[struct{ Enforce []string }](e, p.api("/overview"), p.owner); len(ov.Enforce) != 1 || ov.Enforce[0] != p.slug {
		t.Errorf("overview enforce: %+v", ov)
	}
}

func TestDeriveOutcome(t *testing.T) {
	// redirect.rejected counts toward probing like other denials (SDK twin in client.ts).
	if got := deriveOutcome("redirect.rejected"); got != "denied" {
		t.Errorf("redirect.rejected: %q", got)
	}
}
