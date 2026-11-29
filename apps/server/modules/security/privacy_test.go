// SPDX-License-Identifier: AGPL-3.0-only

package security

import "testing"

// Raw IPs are stored by default; a project can switch to hash only (which clears the stored ones),
// a PUT without storeIp keeps the setting, and the instance switch overrides every project.
func TestStoreIPSetting(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	owner := map[string]string{"X-Test-User": p.owner}
	ips := func() (raw int) {
		for _, ev := range get[struct{ Events []eventJSON }](e, p.api("/events"), p.owner).Events {
			if ev.IP != "" {
				raw++
			}
		}
		return raw
	}
	put := func(body map[string]any) {
		body["mode"], body["autoBlockMinutes"] = "monitor", 60
		if code, _, b := e.do("PUT", p.papi("/policy"), owner, body); code != 200 {
			t.Fatalf("put policy: %d %s", code, b)
		}
	}
	e.send(p, failedLogin("203.0.113.61", "p@x"))
	if n := ips(); n != 1 {
		t.Fatalf("default: %d raw IPs", n)
	}
	put(map[string]any{"storeIp": false})
	if n := ips(); n != 0 {
		t.Errorf("stored IPs not cleared: %d", n)
	}
	put(map[string]any{}) // older clients send no storeIp
	e.send(p, failedLogin("203.0.113.62", "p@x"))
	if n := ips(); n != 0 {
		t.Errorf("hash only: %d raw IPs", n)
	}
	put(map[string]any{"storeIp": true})
	e.mod.storeIP = false // PULSEWARD_SECURITY_STORE_IP=false
	e.send(p, failedLogin("203.0.113.63", "p@x"))
	if n := ips(); n != 0 {
		t.Errorf("instance switch: %d raw IPs", n)
	}
}
