// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func (e *env) activeBlocks(p proj, value string) (n int) {
	e.t.Helper()
	for _, a := range get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions {
		if a.Type == "block" && a.Value == value {
			n++
		}
	}
	return n
}

// One event Postgres cannot store as sent must not fail the batch (the SDK would resend it forever).
func TestIngestUnstorableText(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	res := e.send(p,
		ev("auth.login.failed", map[string]any{"actor": map[string]any{"id": "a\x00b"}, "route": "/x\x00", "userAgent": "u\x00", "service": "s\x00",
			"attributes": map[string]any{"k\x00": []any{"v\x00", map[string]any{"n": 1.5}}}}),
		ev("auth.login.failed", nil))
	if res.Accepted != 2 {
		t.Fatalf("result: %+v", res)
	}
	raw := func(attrs string) string {
		_, _, b := e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + p.key},
			json.RawMessage(fmt.Sprintf(`{"events":[{"id":%q,"type":"access.denied","timestamp":%q,"attributes":%s}]}`, newID(), time.Now().Format(time.RFC3339), attrs)))
		return string(b)
	}
	if b := raw(`{"s":"\ud800"}`); b != `{"accepted":1,"duplicates":0,"rejected":[]}`+"\n" {
		t.Errorf("surrogate: %s", b)
	}
	if b := raw(`{"n":1e999999}`); b != `{"accepted":0,"duplicates":0,"rejected":[{"index":0,"error":"attributes hold a number out of range"}]}`+"\n" {
		t.Errorf("number: %s", b)
	}
}

// Events of a clock running ahead are stored under their arrival time: a resend is still a duplicate.
func TestResendWithClockAhead(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	x := ev("auth.login.failed", map[string]any{"timestamp": time.Now().Add(30 * time.Second).Format(time.RFC3339Nano)})
	e.send(p, x)
	if res := e.send(p, x); res.Accepted != 0 || res.Duplicates != 1 {
		t.Fatalf("resend: %+v", res)
	}
}

// Strangers can cause sign-up and reset floods and make a visitor's browser send failing requests:
// none of them may block anyone.
func TestStrangersCannotBlock(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60, "rules": blockRules("reset_flood", "signup_flood", "probing")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const ip = "203.0.113.171"
	var evs []map[string]any
	for i := range 40 {
		evs = append(evs, ev("auth.password_reset.requested", map[string]any{"ip": fmt.Sprintf("198.51.100.%d", i+1), "actor": map[string]any{"emailHash": hashOf("victim")}}),
			ev("auth.signup", map[string]any{"ip": ip}),
			ev("access.unauthenticated", map[string]any{"ip": ip, "route": "/api/x", "attributes": map[string]any{"embedded": true, "auto": true}}))
	}
	e.send(p, evs...)
	if len(e.findings(p, "rule=reset_flood")) != 1 || len(e.findings(p, "rule=signup_flood")) != 1 {
		t.Error("floods still raise findings")
	}
	if a := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions; len(a) != 0 {
		t.Fatalf("blocked: %+v", a)
	}
}

// An attack that goes on is blocked again once its block expired, but not after someone lifted it.
func TestBlockAgainWhileOpen(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	const ip = "203.0.113.172"
	attack := func() {
		var evs []map[string]any
		for i := range 20 {
			evs = append(evs, failedLogin(ip, fmt.Sprintf("u%d@x", i%3)))
		}
		e.send(p, evs...)
	}
	attack() // on monitor
	if e.activeBlocks(p, ip) != 0 {
		t.Fatal("blocked on monitor")
	}
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60, "rules": blockRules("brute_force_ip")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	attack()
	if n := e.activeBlocks(p, ip); n != 1 {
		t.Fatalf("switched to block: %d blocks", n)
	}
	if _, err := e.pool.Exec(t.Context(), `UPDATE security.actions SET expires_at = now() - interval '1 second' WHERE value = $1`, ip); err != nil {
		t.Fatal(err)
	}
	attack()
	if n := e.activeBlocks(p, ip); n != 1 {
		t.Fatalf("after expiry: %d blocks", n)
	}
	for _, a := range get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions {
		if code, _, b := e.do("POST", p.papi("/actions/"+a.ID+"/revoke"), map[string]string{"X-Test-User": p.owner}, nil); code != 200 {
			t.Fatalf("revoke: %d %s", code, b)
		}
	}
	attack()
	if n := e.activeBlocks(p, ip); n != 0 {
		t.Fatalf("after revoke: %d blocks", n)
	}
}

// Events of one batch share a check: it judges the most severe detection and the first sign-in.
func TestCoalescedChecks(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60, "rules": blockRules("sdk_detection")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const ip = "203.0.113.173"
	now := time.Now()
	login := func(country string, ago time.Duration) map[string]any {
		return ev("auth.login.succeeded", map[string]any{"country": country, "timestamp": now.Add(-ago).Format(time.RFC3339Nano), "actor": map[string]any{"id": "u1"}})
	}
	e.send(p, login("AT", 48*time.Hour))
	e.send(p, login("BR", 2*time.Minute), login("BR", time.Minute),
		ev("detection.scanner", map[string]any{"ip": ip, "severity": "high", "outcome": "blocked"}),
		ev("detection.signup_flood", map[string]any{"ip": ip, "severity": "medium"}))
	if f := e.findings(p, "rule=new_country"); len(f) != 1 {
		t.Errorf("new_country: %+v", f)
	}
	if f := e.findings(p, "rule=sdk_detection"); len(f) != 1 || f[0].Severity != "high" || e.activeBlocks(p, ip) != 1 {
		t.Errorf("sdk_detection: %+v", f)
	}
}

func TestMappedCIDR(t *testing.T) {
	if v, msg := normalizeValue("cidr", "::ffff:203.0.113.0/120"); v != "203.0.113.0/24" || msg != "" {
		t.Errorf("mapped: %q %q", v, msg)
	}
	if _, msg := normalizeValue("cidr", "::ffff:0.0.0.0/90"); msg == "" {
		t.Error("too wide a range accepted")
	}
}
