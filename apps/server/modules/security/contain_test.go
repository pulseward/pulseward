// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const agentScopes = "*.*.view security.findings.comment security.actions.contain"

// An agent's token blocks only a finding's own subject, for a limited time, within the server's limits.
func TestContain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, other := e.project("", ""), e.project("", "")
	agent := map[string]string{"X-Test-User": p.owner, "X-Test-Scopes": agentScopes}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// find raises a scanner finding from ip and makes it severity high.
	find := func(ip string) findingJSON {
		t.Helper()
		for _, r := range []string{"/.env", "/.git/config", "/.aws/credentials"} {
			e.send(p, ev("access.scanner", map[string]any{"ip": ip, "route": r}))
		}
		f := e.findings(p, "rule=scanner&ip="+ip)
		if len(f) != 1 {
			t.Fatalf("finding of %s: %+v", ip, f)
		}
		exec(`UPDATE security.findings SET severity = 'high' WHERE id = $1`, f[0].ID)
		return f[0]
	}
	body := map[string]any{"minutes": 60, "reason": "scans for secrets"}
	contain := func(id string, b any) (int, string) {
		t.Helper()
		code, _, out := e.do("POST", p.papi("/findings/"+id+"/contain"), agent, b)
		return code, string(out)
	}
	refused := func(name, id, want string) {
		t.Helper()
		if code, out := contain(id, body); code != 409 || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}

	f := find("203.0.113.20")
	refused("switched off", f.ID, "may not block in this project")
	policy := map[string]any{"autoBlockMinutes": 60, "agentBlocks": true}
	if code, out := e.putPolicy(p, policy); code != 200 || !strings.Contains(string(out), `"agentBlocks":true`) {
		t.Fatalf("policy: %d %s", code, out)
	}
	// Absent: unchanged.
	if code, out := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60}); code != 200 || !strings.Contains(string(out), `"agentBlocks":true`) {
		t.Fatalf("policy without the field: %d %s", code, out)
	}

	// Who may: no session, no token without the permission, no other tenant or project.
	for name, h := range map[string]map[string]string{
		"triage token": {"X-Test-User": p.owner, "X-Test-Scopes": "*.*.view security.findings.manage"},
		"other org":    {"X-Test-User": other.owner, "X-Test-Scopes": "*"},
	} {
		if code, _, _ := e.do("POST", p.papi("/findings/"+f.ID+"/contain"), h, body); code != 404 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _, _ := e.do("POST", p.papi("/findings/"+f.ID+"/contain"), map[string]string{"X-Test-User": p.owner}, body); code != 403 {
		t.Errorf("session: %d", code)
	}
	sibling := e.project(p.org, p.owner)
	for name, path := range map[string]string{
		"other tenant's finding": other.papi("/findings/" + f.ID + "/contain"),
		"sibling project":        sibling.papi("/findings/" + f.ID + "/contain"),
	} {
		h := map[string]string{"X-Test-User": p.owner, "X-Test-Scopes": agentScopes}
		if strings.HasPrefix(name, "other") {
			h["X-Test-User"] = other.owner
		}
		if code, _, _ := e.do("POST", path, h, body); code != 404 {
			t.Errorf("%s: %d", name, code)
		}
	}
	// The same token can neither use the general action route nor close the finding.
	if code, _, _ := e.do("POST", p.papi("/actions"), agent, map[string]any{"type": "block", "kind": "ip", "value": "203.0.113.99"}); code != 404 {
		t.Errorf("agent used /actions: %d", code)
	}
	if code, _, _ := e.do("PATCH", p.api("/findings/"+f.ID), agent, map[string]any{"status": "false_positive"}); code != 404 {
		t.Errorf("agent closed the finding: %d", code)
	}

	// No target, no endless block, a reason.
	for _, b := range []map[string]any{{"minutes": 60}, {"reason": "x"}, {"minutes": 1441, "reason": "x"}} {
		if code, _ := contain(f.ID, b); code != 422 {
			t.Errorf("%v: %d", b, code)
		}
	}
	if code, _ := contain(f.ID, map[string]any{"minutes": 60, "reason": "x", "value": "198.51.100.1"}); code != 400 {
		t.Errorf("a target was accepted: %d", code)
	}

	code, out := contain(f.ShortID, body)
	var r struct{ Action actionJSON }
	if code != 201 || json.Unmarshal([]byte(out), &r) != nil {
		t.Fatalf("contain: %d %s", code, out)
	}
	if a := r.Action; a.Type != "block" || a.Value != "203.0.113.20" || a.ExpiresAt == nil || a.Automatic || !a.ByAgent || a.OrgWide || a.Reason != "scans for secrets" {
		t.Errorf("action: %+v", a)
	}
	if !e.audit.has("security.finding.contained", f.ID) {
		t.Error("not audited")
	}
	if got := e.findings(p, "rule=scanner&ip=203.0.113.20"); got[0].Status != "open" || got[0].Response != "blocked" {
		t.Errorf("finding after: %+v", got[0])
	}
	refused("already blocked", f.ID, "already blocked")
	if code, _, out := e.do("POST", p.papi("/actions/"+r.Action.ID+"/revoke"), map[string]string{"X-Test-User": p.owner}, nil); code != 200 {
		t.Fatalf("revoke: %d %s", code, out)
	}
	refused("lifted by a person", f.ID, "lifted")

	// Limits of the finding and its subject.
	low := find("203.0.113.21")
	exec(`UPDATE security.findings SET severity = 'medium' WHERE id = $1`, low.ID)
	refused("medium", low.ID, "severity high")
	old := find("203.0.113.22")
	exec(`UPDATE security.findings SET last_seen = now() - interval '25 hours' WHERE id = $1`, old.ID)
	refused("old", old.ID, "24 hours ago")
	closed := find("203.0.113.23")
	exec(`UPDATE security.findings SET status = 'resolved' WHERE id = $1`, closed.ID)
	refused("closed", closed.ID, "closed")
	flood := find("203.0.113.24")
	for _, rule := range []string{"signup_flood", "reset_flood", "cross_site_probing", "gone"} {
		exec(`UPDATE security.findings SET rule = $2 WHERE id = $1`, flood.ID, rule)
		refused(rule, flood.ID, "never blocks")
	}
	office := find("203.0.113.25")
	e.send(p, ev("auth.login.succeeded", map[string]any{"ip": "203.0.113.25", "actor": map[string]any{"id": "u1"}}))
	refused("shared network", office.ID, "signed in from this IP")
	listed := find("192.0.2.40")
	e.post(p.papi("/actions"), p.owner, map[string]any{"type": "allow", "kind": "account", "value": "u1"}) // must not break the IP comparison
	e.post(p.papi("/actions"), p.owner, map[string]any{"type": "allow", "kind": "cidr", "value": "192.0.2.0/24"})
	refused("allowlist", listed.ID, "allowlist")

	// An IPv6 attacker is blocked as its /64; the account of a brute force keeps its known IPs.
	v6 := find("2001:db8:1:2::9")
	if code, out := contain(v6.ID, body); code != 201 || !strings.Contains(out, `"value":"2001:db8:1:2::/64"`) {
		t.Errorf("IPv6: %d %s", code, out)
	}
	e.send(p, ev("detection.brute_force_account", map[string]any{"ip": "203.0.113.26", "outcome": "detected", "severity": "high",
		"actor": map[string]any{"emailHash": hashOf("victim")}, "attributes": map[string]any{"subjectKind": "account"}}))
	victim := e.findings(p, "rule=sdk_detection")
	if len(victim) != 1 {
		t.Fatalf("sdk finding: %+v", victim)
	}
	if code, out = contain(victim[0].ID, body); code != 201 || json.Unmarshal([]byte(out), &r) != nil {
		t.Fatalf("account: %d %s", code, out)
	}
	var known bool
	if err := e.pool.QueryRow(ctx, `SELECT except_known_ips FROM security.actions WHERE id = $1`, r.Action.ID).Scan(&known); err != nil || !known {
		t.Errorf("the victim's known IPs are locked out: %v %v", known, err)
	}

	// Three blocks so far: of ten parallel requests seven fit the hour.
	ids := make([]string, 10)
	for i := range ids {
		ids[i] = find(fmt.Sprintf("198.51.100.%d", i+10)).ID
	}
	var ok, over atomic.Int32
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			switch code, out := contain(id, body); {
			case code == 201:
				ok.Add(1)
			case code == 409 && strings.Contains(out, "within an hour"):
				over.Add(1)
			default:
				t.Errorf("parallel: %d %s", code, out)
			}
		})
	}
	wg.Wait()
	if ok.Load() != containPerHour-3 || over.Load() != 3 {
		t.Errorf("parallel: %d blocked, %d refused", ok.Load(), over.Load())
	}
}

// The assessment route comments with the comment-only permission; the comment routes keep theirs.
func TestAssessment(t *testing.T) {
	e := newEnv(t)
	p, other := e.project("", ""), e.project("", "")
	for range 10 {
		e.send(p, failedLogin("198.51.100.4", "x@y"))
	}
	f := e.findings(p, "")[0]
	agent := map[string]string{"X-Test-User": p.owner, "X-Test-Scopes": agentScopes}
	if code, _, out := e.do("POST", p.api("/findings/"+f.ID+"/assessment"), agent, map[string]string{"body": "An attack."}); code != 201 {
		t.Fatalf("assess: %d %s", code, out)
	}
	if code, _, _ := e.do("POST", p.api("/findings/"+f.ID+"/comments"), agent, map[string]string{"body": "x"}); code != 404 {
		t.Errorf("comment route without its permission: %d", code)
	}
	if code, _, _ := e.do("POST", other.api("/findings/"+f.ID+"/assessment"), map[string]string{"X-Test-User": other.owner}, map[string]string{"body": "x"}); code != 404 {
		t.Errorf("other tenant: %d", code)
	}
	if code, _, _ := e.do("POST", p.api("/findings/"+f.ID+"/assessment"), map[string]string{"X-Test-User": p.owner, "X-Test-Scopes": "*.*.view"}, map[string]string{"body": "x"}); code != 404 {
		t.Errorf("read-only token: %d", code)
	}
	if _, _, out := e.do("GET", p.api("/findings/"+f.ID+"/comments"), agent, nil); !strings.Contains(string(out), "An attack.") {
		t.Errorf("not among the comments: %s", out)
	}
}
