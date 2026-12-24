// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"
)

// A finding says what was done about it (response), block actions count the requests the SDKs
// refused for them, and those refusal reports raise no findings of their own.
func TestFindingResponse(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 30, "rules": blockRules("scanner", "bot_traffic")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const ip = "203.0.113.180"
	for _, r := range []string{"/.env", "/.git/config", "/.aws/credentials"} {
		e.send(p, ev("access.scanner", map[string]any{"ip": ip, "route": r}))
	}
	f := e.findings(p, "rule=scanner")
	if len(f) != 1 || f[0].Response != "blocked" {
		t.Fatalf("scanner finding: %+v", f)
	}
	acts := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true&type=block"), p.owner).Actions
	if len(acts) != 1 || acts[0].Refused == nil || *acts[0].Refused != 0 {
		t.Fatalf("block: %+v", acts)
	}
	block := acts[0].ID

	// The policy names the block's ID, which the SDK reports with the requests it refuses.
	_, _, body := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + p.key}, nil)
	var doc policyDoc
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Blocklist) != 1 || doc.Blocklist[0].ID != block {
		t.Fatalf("policy blocklist: %v %s", err, body)
	}

	// A second rule on the blocked IP adds no block but names the one in force.
	var bots []map[string]any
	for i := range 20 {
		bots = append(bots, ev("page.view", map[string]any{"ip": ip, "route": fmt.Sprintf("/p%d", i), "userAgent": "curl/8.4.0"}))
	}
	e.send(p, bots...)
	bf := e.findings(p, "rule=bot_traffic")
	if len(bf) != 1 || bf[0].Response != "blocked" {
		t.Fatalf("bot finding: %+v", bf)
	}
	var det struct {
		Actions []actionJSON
	}
	det = get[struct{ Actions []actionJSON }](e, p.api("/findings/"+bf[0].ShortID), p.owner)
	if len(det.Actions) != 1 || det.Actions[0].ID != block {
		t.Errorf("covering block on the detail: %+v", det.Actions)
	}

	// Refusal reports count per block and raise nothing, even with a scanner route and a bot client.
	refusal := func(ip, action string, n int) map[string]any {
		return ev("access.blocked", map[string]any{"ip": ip, "route": "/.env", "userAgent": "curl/8.4.0", "status": 403,
			"attributes": map[string]any{"reason": "blocklist", "action": action, "count": n}})
	}
	var noise []map[string]any
	for range 30 {
		noise = append(noise, refusal("203.0.113.181", "00000000-0000-0000-0000-000000000000", 1))
	}
	e.send(p, append(noise, refusal(ip, block, 5), refusal(ip, block, 2))...)
	if got := e.findings(p, "ip=203.0.113.181&status=all"); len(got) != 0 {
		t.Errorf("findings from refusal reports: %+v", got)
	}
	acts = get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true&type=block"), p.owner).Actions
	if len(acts) != 1 || *acts[0].Refused != 7 {
		t.Errorf("refused: %+v", acts)
	}

	// The SDK blocked locally: app_blocked, with the requests its rule refused since.
	const ip2 = "203.0.113.182"
	e.send(p, ev("detection.brute_force_ip", map[string]any{"ip": ip2, "outcome": "blocked", "severity": "high", "attributes": map[string]any{"subjectKind": "ip"}}))
	e.send(p, ev("access.blocked", map[string]any{"ip": ip2, "attributes": map[string]any{"reason": "rule", "rule": "brute_force_ip", "count": 4}}),
		ev("access.blocked", map[string]any{"ip": ip2, "attributes": map[string]any{"reason": "rule", "rule": "probing", "count": 9}}))
	sf := e.findings(p, "ip="+ip2)
	if len(sf) != 1 || sf[0].Response != "app_blocked" {
		t.Fatalf("sdk finding: %+v", sf)
	}
	app := get[struct{ AppRefused *int64 }](e, p.api("/findings/"+sf[0].ShortID), p.owner)
	if app.AppRefused == nil || *app.AppRefused != 4 {
		t.Errorf("appRefused: %v", app.AppRefused)
	}
	// "Rule action now" is the action of the SDK rule that blocked, not of sdk_detection (monitor here).
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 30, "rules": blockRules("scanner", "bot_traffic", "brute_force_ip")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	if d := get[struct{ Policy struct{ Action string } }](e, p.api("/findings/"+sf[0].ShortID), p.owner); d.Policy.Action != "block" {
		t.Errorf("rule action now: %q", d.Policy.Action)
	}

	// Filter and 422.
	if got := e.findings(p, "response=blocked&status=all"); len(got) != 2 {
		t.Errorf("response=blocked: %+v", got)
	}
	if got := e.findings(p, "response=app_blocked,none&status=all"); len(got) != 1 {
		t.Errorf("response=app_blocked,none: %+v", got)
	}
	if code, _, b := e.do("GET", p.api("/findings?response=mitigated"), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
		t.Errorf("response=mitigated: %d %s", code, b)
	}
	// Another org sees none of it.
	q := e.project("", "")
	if got := e.findings(q, "response=blocked&status=all"); len(got) != 0 {
		t.Errorf("other tenant: %+v", got)
	}
}

// An open finding blocked automatically is auto_handled, not open, until its block is revoked or the
// subject went on after it expired; findings of an attacker who got in stay open. q searches.
func TestAutoHandledAndSearch(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 30, "rules": blockRules("scanner")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const ip = "203.0.113.190"
	for _, r := range []string{"/.env", "/.git/config", "/.aws/credentials"} {
		e.send(p, ev("access.scanner", map[string]any{"ip": ip, "route": r}))
	}
	e.send(p, ev("detection.brute_force_ip", map[string]any{"ip": "203.0.113.191", "outcome": "blocked", "severity": "high", "attributes": map[string]any{"subjectKind": "ip"}}))
	want := func(what string, n int, query string) {
		t.Helper()
		if got := e.findings(p, query); len(got) != n {
			t.Errorf("%s: %s = %d findings, want %d: %+v", what, query, len(got), n, got)
		}
	}
	openCount := func() int {
		return get[struct{ Totals struct{ OpenFindings int } }](e, p.api("/overview"), p.owner).Totals.OpenFindings
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := e.pool.Exec(t.Context(), sql, p.id); err != nil {
			t.Fatal(err)
		}
	}
	want("blocked", 2, "status=auto_handled")
	want("blocked", 0, "status=open")
	want("blocked", 0, "status=active")
	if n := openCount(); n != 0 {
		t.Errorf("open count: %d", n)
	}
	f := e.findings(p, "rule=scanner")[0]

	for q, n := range map[string]int{"vulnerability SCAN": 1, "brute force": 1, "brute_force": 1, "sdk_detection": 1, "203.0.113.19": 2, ip: 1, f.ShortID: 1, "%": 0, "nothing": 0} {
		want("search", n, "q="+url.QueryEscape(q))
	}
	other := e.project("", "")
	if got := e.findings(other, "q="+ip); len(got) != 0 {
		t.Errorf("other tenant: %+v", got)
	}

	owner := map[string]string{"X-Test-User": p.owner}
	if code, _, _ := e.do("PATCH", p.api("/findings/"+f.ID), owner, map[string]any{"status": "auto_handled"}); code != 422 {
		t.Errorf("set auto_handled: %d", code)
	}
	exec(`UPDATE security.findings SET rule = 'compromise_after_attack' WHERE project_id = $1 AND rule = 'scanner'`)
	want("attacker got in", 1, "status=open")
	exec(`UPDATE security.findings SET rule = 'scanner' WHERE project_id = $1 AND rule = 'compromise_after_attack'`)

	exec(`UPDATE security.findings SET last_seen = now() + interval '1 hour' WHERE project_id = $1 AND rule = 'scanner'`)
	want("went on after the block", 1, "status=open")
	exec(`UPDATE security.findings SET last_seen = now() WHERE project_id = $1 AND rule = 'scanner'`)
	want("covered again", 0, "status=open")

	block := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true&type=block"), p.owner).Actions[0]
	if code, _, b := e.do("POST", p.papi("/actions/"+block.ID+"/revoke"), owner, nil); code != 200 {
		t.Fatalf("revoke: %d %s", code, b)
	}
	want("revoked", 1, "status=open")
	if n := openCount(); n != 1 {
		t.Errorf("open count after revoke: %d", n)
	}
}

// A profile says until when the app's SDK blocks its subject locally: only while the rule is on block,
// only for the kind of subject the rule blocks, until the blocks are lifted, and only in its own org.
func TestProfileAppBlock(t *testing.T) {
	e := newEnv(t)
	p, q := e.project("", ""), e.project("", "")
	const ip, user = "203.0.113.190", "usr_probe"
	until := func(p proj, path string) *time.Time {
		return get[struct{ AppBlockedUntil *time.Time }](e, p.api(path), p.owner).AppBlockedUntil
	}
	detection := func(seconds any) map[string]any {
		return ev("detection.authz_probe", map[string]any{"ip": ip, "actor": map[string]any{"id": user}, "outcome": "blocked", "severity": "high",
			"attributes": map[string]any{"rule": "authz_probe", "subjectKind": "account", "blockSeconds": seconds}})
	}
	e.send(p, detection(3600), detection("forged"), detection(1e300))
	if got := until(p, "/accounts/"+user); got != nil {
		t.Errorf("rule on monitor: blocked until %v", got)
	}
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 30, "rules": blockRules("authz_probe")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	if got := until(p, "/accounts/"+user); got == nil || time.Until(*got) < 59*time.Minute {
		t.Errorf("account: blocked until %v", got)
	}
	if got := until(p, "/ips/"+ip); got != nil {
		t.Errorf("the IP is not what the rule blocked: %v", got)
	}
	if got := until(q, "/accounts/"+user); got != nil {
		t.Errorf("other tenant: %v", got)
	}
	e.post(p.papi("/actions"), p.owner, map[string]any{"type": "clear", "kind": "account", "value": user})
	if got := until(p, "/accounts/"+user); got != nil {
		t.Errorf("after lifting local blocks: %v", got)
	}
}
