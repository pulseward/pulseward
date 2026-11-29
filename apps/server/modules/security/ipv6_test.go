// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestIPGroup(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.5":             "203.0.113.5",
		"::ffff:203.0.113.5":      "203.0.113.5",
		"2001:db8:1:2:aaaa::1":    "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:1:2:3": "2001:db8:1:2::/64",
		"2001:DB8:1:2::9%eth0":    "2001:db8:1:2::/64",
		"not an ip":               "not an ip",
		"2001:db8:1:3::1":         "2001:db8:1:3::/64",
	} {
		if got := ipGroup(in); got != want {
			t.Errorf("ipGroup(%q) = %q, want %q", in, got, want)
		}
	}
	m := &Module{ipKey: []byte("k")}
	if m.ipHash("2001:db8::1") != m.ipHash("2001:db8::ffff:2") || m.ipHash("2001:db8::1") == m.ipHash("2001:db8:0:1::1") {
		t.Error("ipHash does not group IPv6 by /64")
	}
}

// Addresses rotated inside one IPv6 /64 count as one IP, like in the SDK; another /64 does not.
func TestIPv6RulesBySlash64(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	var evs []map[string]any
	for i := range 20 { // brute_force_ip: 20 failed sign-ins, each from a new address of the /64
		evs = append(evs, failedLogin(fmt.Sprintf("2001:db8:1:2:%x::1", i+1), "v6@x"))
	}
	for range 19 {
		evs = append(evs, failedLogin("2001:db8:1:3::1", "v6@x"))
	}
	e.send(p, evs...)
	f := e.findings(p, "rule=brute_force_ip")
	if len(f) != 1 || !strings.HasPrefix(f[0].IP, "2001:db8:1:2:") {
		t.Fatalf("findings: %+v", f)
	}
	// Any address of the /64 finds its events and profile.
	if n := len(get[struct{ Events []eventJSON }](e, p.api("/events?ip=2001:db8:1:2:ffff::7"), p.owner).Events); n != 20 {
		t.Errorf("events of the /64: %d", n)
	}
	prof := get[struct{ Findings []findingJSON }](e, p.api("/ips/2001:db8:1:2::99"), p.owner)
	if len(prof.Findings) != 1 {
		t.Errorf("ip profile: %+v", prof)
	}
}

// An automatic block of an IPv6 attacker covers its /64, and revoking it clears the /64 in the SDKs.
func TestIPv6AutoBlockCoversSlash64(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	owner := map[string]string{"X-Test-User": p.owner}
	if code, _, body := e.do("PUT", p.papi("/policy"), owner, map[string]any{"mode": "enforce", "autoBlock": true, "autoBlockMinutes": 15}); code != 200 {
		t.Fatalf("put policy: %d %s", code, body)
	}
	var evs []map[string]any
	for i := range 20 {
		evs = append(evs, failedLogin(fmt.Sprintf("2001:db8:5:6:%x::1", i+1), fmt.Sprintf("u%d@x", i%3)))
	}
	e.send(p, evs...)
	var block *actionJSON
	for _, a := range get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions {
		if a.Kind == "cidr" {
			block = &a
		}
	}
	if block == nil || block.Value != "2001:db8:5:6::/64" {
		t.Fatalf("auto block: %+v", block)
	}
	if code, _, body := e.do("POST", p.papi("/actions/"+block.ID+"/revoke"), owner, nil); code != 200 {
		t.Fatalf("revoke: %d %s", code, body)
	}
	_, _, body := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + p.key}, nil)
	var d policyDoc
	_ = json.Unmarshal(body, &d)
	if !slices.Contains(d.Clear, clearEntry{block.ID, "ip", "2001:db8:5:6::"}) {
		t.Errorf("clear: %s", body)
	}
}
