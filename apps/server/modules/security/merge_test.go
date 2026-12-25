// SPDX-License-Identifier: AGPL-3.0-only

package security

import "testing"

// A detection of an SDK rule Pulseward evaluates too joins that rule's finding instead of opening a
// second one; without enough events of its own, or for SDK-only rules, it keeps its own finding.
func TestSDKDetectionJoinsPlatformFinding(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	det := func(ip, rule, kind string, more map[string]any) map[string]any {
		f := map[string]any{"ip": ip, "outcome": "blocked", "severity": "high", "attributes": map[string]any{"rule": rule, "subjectKind": kind}}
		for k, v := range more {
			f[k] = v
		}
		return ev("detection."+rule, f)
	}
	scan := func(ip string) map[string]any {
		return ev("access.scanner", map[string]any{"ip": ip, "route": "/wp-login.php", "outcome": "blocked", "status": 429})
	}
	one := func(what, query, rule, response string) findingJSON {
		t.Helper()
		f := e.findings(p, query+"&status=all")
		if len(f) != 1 || f[0].Rule != rule || f[0].Response != response {
			t.Fatalf("%s: %+v", what, f)
		}
		return f[0]
	}

	const ip = "203.0.113.210"
	e.send(p, scan(ip), scan(ip), scan(ip), det(ip, "scanner", "ip", nil))
	one("same batch", "ip="+ip, "scanner", "app_blocked")

	const later = "203.0.113.211"
	e.send(p, scan(later), scan(later), scan(later))
	e.send(p, det(later, "scanner", "ip", nil))
	f := one("detection later", "ip="+later, "scanner", "app_blocked")

	// A dismissed finding suppresses the SDK's detection of the same rule too.
	if code, _, b := e.do("PATCH", p.api("/findings/"+f.ID), map[string]string{"X-Test-User": p.owner}, map[string]any{"status": "dismissed"}); code != 200 {
		t.Fatalf("dismiss: %d %s", code, b)
	}
	e.send(p, scan(later), det(later, "scanner", "ip", nil))
	one("dismissed", "ip="+later, "scanner", "app_blocked")

	// The SDK's higher severity is kept: probing is medium here, high in the SDK.
	const prober = "203.0.113.212"
	var probes []map[string]any
	for range 30 {
		probes = append(probes, ev("access.not_found", map[string]any{"ip": prober, "route": "/x"}))
	}
	e.send(p, append(probes, det(prober, "probing", "ip", nil))...)
	if f := one("probing", "ip="+prober, "probing", "app_blocked"); f.Severity != "high" {
		t.Errorf("severity: %s", f.Severity)
	}

	// Accounts too.
	var logins []map[string]any
	for range 10 {
		logins = append(logins, ev("auth.login.failed", map[string]any{"actor": map[string]any{"id": "victim"}}))
	}
	e.send(p, append(logins, det("", "brute_force_account", "account", map[string]any{"actor": map[string]any{"id": "victim"}}))...)
	one("account", "account=victim", "brute_force_account", "app_blocked")

	// Too few stored events, a rule only the SDK has, and an IP detection of an account rule.
	e.send(p, det("203.0.113.213", "scanner", "ip", nil))
	one("events missing", "ip=203.0.113.213", "sdk_detection", "app_blocked")
	e.send(p, det("203.0.113.214", "hammering", "ip", nil))
	one("SDK only", "ip=203.0.113.214", "sdk_detection", "app_blocked")
	e.send(p, det("203.0.113.215", "reset_flood", "ip", nil))
	one("other subject", "ip=203.0.113.215", "sdk_detection", "app_blocked")

	// A joined detection hides no SDK-only one of the same batch.
	const both = "203.0.113.216"
	e.send(p, scan(both), scan(both), scan(both), det(both, "hammering", "ip", nil), det(both, "scanner", "ip", nil))
	if f := e.findings(p, "ip="+both); len(f) != 2 {
		t.Errorf("hammering and scanner: %+v", f)
	}

	// "Detected by the SDK" on Block still blocks when the rule itself is on Monitor.
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 30, "rules": blockRules("sdk_detection")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const strict = "203.0.113.217"
	e.send(p, scan(strict), scan(strict), scan(strict), det(strict, "scanner", "ip", nil))
	if n := e.activeBlocks(p, strict); n != 1 {
		t.Errorf("sdk_detection on block: %d blocks", n)
	}

	// Refused scanner requests are not counted as blocked again: access.blocked reports them.
	q := e.project("", "")
	e.send(q, scan(ip), ev("access.blocked", map[string]any{"ip": ip, "attributes": map[string]any{"reason": "rule", "rule": "scanner", "count": 1}}))
	if n := get[struct{ Totals struct{ Blocked int } }](e, q.api("/overview"), q.owner).Totals.Blocked; n != 1 {
		t.Errorf("overview blocked: %d", n)
	}
	if n := get[struct{ Stats profileStats }](e, q.api("/ips/"+ip), q.owner).Stats.Blocked; n != 1 {
		t.Errorf("IP profile blocked: %d", n)
	}
}
