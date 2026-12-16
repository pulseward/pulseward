// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func (e *env) putPolicy(p proj, body map[string]any) (int, []byte) {
	e.t.Helper()
	code, _, b := e.do("PUT", p.papi("/policy"), map[string]string{"X-Test-User": p.owner}, body)
	return code, b
}

// enforced is the rules map of the old global "enforce mode with auto block": every rule that
// blocked then, set to block.
func enforced() map[string]any {
	out := map[string]any{}
	s := policySettings{Mode: "enforce", AutoBlock: true}
	for _, r := range allRules() {
		if c := r.Default; legacyAction(s, r, c) == "block" {
			c.Action = "block"
			out[r.Name] = c
		}
	}
	return out
}

// blockRules is a PUT /policy rules map setting the named rules to block with their defaults.
func blockRules(names ...string) map[string]any {
	out := map[string]any{}
	for _, r := range allRules() {
		if slices.Contains(names, r.Name) {
			c := r.Default
			c.Action = "block"
			out[r.Name] = c
		}
	}
	return out
}

func TestBotTraffic(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60,
		"rules": map[string]any{"bot_traffic": map[string]any{"action": "monitor", "limit": 3, "windowSeconds": 600}}}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	req := func(typ, ip, ua, route string) map[string]any {
		return ev(typ, map[string]any{"ip": ip, "userAgent": ua, "route": route})
	}
	const google = "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
	// A known crawler on public pages and scanner routes never counts.
	e.send(p, req("access.not_found", "203.0.113.60", google, "/a"), req("access.not_found", "203.0.113.60", google, "/b"),
		req("access.denied", "203.0.113.60", google, "/c"), req("access.scanner", "203.0.113.61", "curl/8.4.0", "/.env"),
		req("access.not_found", "203.0.113.61", "curl/8.4.0", "/.git/config"), req("access.denied", "203.0.113.61", "curl/8.4.0", "/x"))
	if f := e.findings(p, "rule=bot_traffic"); len(f) != 0 {
		t.Fatalf("crawler or scanner counted: %+v", f)
	}
	// Automation clients count anywhere, a crawler on auth endpoints.
	e.send(p, req("access.unauthenticated", "203.0.113.62", "python-requests/2.31.0", "/api/a"), req("access.denied", "203.0.113.62", "Go-http-client/1.1", "/api/b"),
		req("input.rejected", "203.0.113.62", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/120.0.0.0 Safari/537.36", "/api/c"))
	e.send(p, req("auth.login.failed", "203.0.113.60", google, "/login"))
	f := e.findings(p, "rule=bot_traffic")
	if len(f) != 1 || f[0].Severity != "medium" || f[0].IP != "203.0.113.62" {
		t.Fatalf("bot findings: %+v", f)
	}
	// Two more auth requests of the crawler reach the limit for its IP too (its public pages never count).
	e.send(p, req("auth.login.failed", "203.0.113.60", google, "/login"), req("auth.signup", "203.0.113.60", google, "/signup"))
	if f := e.findings(p, "rule=bot_traffic"); len(f) != 2 {
		t.Fatalf("crawler on auth endpoints: %+v", f)
	}
	// The events carry the bot device type (the event list's badge).
	evs := get[struct{ Events []eventJSON }](e, p.api("/events?ip=203.0.113.62"), p.owner).Events
	if len(evs) != 3 || evs[0].Client["deviceType"] != "bot" {
		t.Errorf("bot device type: %+v", evs)
	}
}

func TestRuleSeverityAndAction(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	base := map[string]any{"autoBlockMinutes": 60}
	with := func(rules map[string]any) map[string]any {
		out := map[string]any{"rules": rules}
		for k, v := range base {
			out[k] = v
		}
		return out
	}
	rule := func(limit, block int, extra map[string]any) map[string]any {
		r := map[string]any{"action": "block", "limit": limit, "windowSeconds": 600, "blockSeconds": block}
		for k, v := range extra {
			r[k] = v
		}
		return r
	}
	// 422 per field.
	code, b := e.putPolicy(p, with(map[string]any{"probing": rule(5, 0, map[string]any{"severity": "extreme"}), "hammering": rule(5, 0, map[string]any{"action": "enforce"})}))
	var verr struct {
		Error struct{ Fields map[string]string }
	}
	_ = json.Unmarshal(b, &verr)
	if code != 422 || verr.Error.Fields["rules.probing.severity"] == "" || verr.Error.Fields["rules.hammering.action"] == "" {
		t.Fatalf("validation: %d %s", code, b)
	}
	// Every rule starts on monitor (opt-in rules off).
	pol := get[struct {
		Rules   map[string]ruleConfig
		Catalog []ruleInfo
	}](e, p.papi("/policy"), p.owner)
	for _, name := range []string{"scanner", "api_hammering", "hammering"} {
		if r := pol.Rules[name]; r.Action != "monitor" || !r.Enabled || r.AutoBlock != nil {
			t.Errorf("%s default: %+v", name, r)
		}
	}
	// api_hammering (medium) on block blocks for its own 2 minutes; brute_force_ip on monitor does
	// not; probing raised to high reports high and blocks for the project's 60 minutes.
	code, b = e.putPolicy(p, with(map[string]any{
		"api_hammering":  rule(2, 120, nil),
		"brute_force_ip": rule(2, 3600, map[string]any{"action": "monitor"}),
		"probing":        rule(2, 900, map[string]any{"severity": "high"}),
	}))
	if code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	e.send(p, ev("rate.limited", map[string]any{"ip": "203.0.113.70"}), ev("rate.limited", map[string]any{"ip": "203.0.113.70"}))
	e.send(p, failedLogin("203.0.113.71", "a@x"), failedLogin("203.0.113.71", "b@x"))
	e.send(p, ev("access.denied", map[string]any{"ip": "203.0.113.72"}), ev("access.denied", map[string]any{"ip": "203.0.113.72"}))
	if f := e.findings(p, "rule=probing"); len(f) != 1 || f[0].Severity != "high" {
		t.Fatalf("probing severity: %+v", f)
	}
	acts := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions
	byIP := map[string]actionJSON{}
	for _, a := range acts {
		byIP[a.Value] = a
	}
	if a, ok := byIP["203.0.113.70"]; !ok || a.ExpiresAt == nil || time.Until(*a.ExpiresAt) > 3*time.Minute {
		t.Errorf("api_hammering block: %+v", a)
	}
	if _, ok := byIP["203.0.113.71"]; ok {
		t.Error("brute_force_ip blocked on monitor")
	}
	if a, ok := byIP["203.0.113.72"]; !ok || time.Until(*a.ExpiresAt) < 50*time.Minute {
		t.Errorf("probing block: %+v", a)
	}
	// The policy document carries the overrides to the SDKs.
	_, _, body := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + p.key}, nil)
	if !strings.Contains(string(body), `"probing":{"action":"block","enabled":true,"limit":2,"windowSeconds":600,"blockSeconds":900,"severity":"high"`) {
		t.Errorf("policy document: %s", body)
	}
}

func TestWouldBlock(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 30}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	for _, r := range []string{"/.env", "/.git/config", "/.aws/credentials"} {
		e.send(p, ev("access.scanner", map[string]any{"ip": "203.0.113.80", "route": r}))
	}
	f := e.findings(p, "wouldBlock=true")
	if len(f) != 1 || f[0].Rule != "scanner" {
		t.Fatalf("would-block findings: %+v", f)
	}
	var d struct {
		WouldBlock struct {
			Kind, Value string
			Seconds     int
		}
	}
	_ = json.Unmarshal(f[0].Details, &d)
	if d.WouldBlock.Kind != "ip" || d.WouldBlock.Value != "203.0.113.80" || d.WouldBlock.Seconds != 1800 {
		t.Errorf("details: %s", f[0].Details)
	}
	if acts := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions; len(acts) != 0 {
		t.Errorf("monitor mode created actions: %+v", acts)
	}
	// Later updates of the open finding keep wouldBlock.
	e.send(p, ev("access.scanner", map[string]any{"ip": "203.0.113.80", "route": "/.npmrc"}))
	if f := e.findings(p, "wouldBlock=true"); len(f) != 1 || !strings.Contains(string(f[0].Details), "wouldBlock") || !strings.Contains(string(f[0].Details), `"measured":4`) {
		t.Errorf("updated finding: %+v", f)
	}
	// Updating the open finding takes no number: the counter only moves for new findings.
	var last int64
	if err := e.pool.QueryRow(t.Context(), `SELECT last_number FROM security.finding_counters WHERE project_id = $1`, p.id).Scan(&last); err != nil || last != 1 {
		t.Errorf("counter after update: %d %v", last, err)
	}
	// The SDKs' would-be blocks count by their count attribute; the same IP is one subject.
	wb := func(ip string, n any) map[string]any {
		return ev(wouldBlockType, map[string]any{"ip": ip, "attributes": map[string]any{"rule": "scanner", "subjectKind": "ip", "count": n}})
	}
	r := e.send(p, wb("203.0.113.80", 5), wb("203.0.113.80", 1), wb("203.0.113.81", "x"), wb("203.0.113.81", 1e12))
	if r.Accepted != 4 {
		t.Fatalf("ingest: %+v", r)
	}
	evs := get[struct{ Events []eventJSON }](e, p.api("/events?type="+wouldBlockType), p.owner).Events
	if len(evs) != 4 || evs[0].Outcome != "detected" {
		t.Errorf("would-block events: %+v", evs)
	}
	ov := get[struct {
		WouldBlock struct{ Requests, Findings, Subjects int }
	}](e, p.api("/overview"), p.owner)
	if ov.WouldBlock.Requests != 5+1+1+1_000_000 || ov.WouldBlock.Findings != 1 || ov.WouldBlock.Subjects != 2 {
		t.Errorf("overview: %+v", ov.WouldBlock)
	}
	// The SDK's reports raise nothing themselves: a scanner route, a denied outcome and a bot client
	// on would-block events open no finding (scanner, probing, bot_traffic).
	var reports []map[string]any
	for range 40 {
		reports = append(reports, ev(wouldBlockType, map[string]any{"ip": "203.0.113.82", "route": "/.env", "outcome": "denied", "userAgent": "curl/8.4.0",
			"attributes": map[string]any{"rule": "scanner", "subjectKind": "ip", "count": 1}}))
	}
	e.send(p, reports...)
	if f := e.findings(p, "ip=203.0.113.82"); len(f) != 0 {
		t.Errorf("findings from would-block reports: %+v", f)
	}
	// Created-in-range filter and 422.
	if f := e.findings(p, "wouldBlock=true&from="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+"&to="+time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339)); len(f) != 0 {
		t.Errorf("from/to: %+v", f)
	}
	if code, _, b := e.do("GET", p.api("/findings?wouldBlock=yes"), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
		t.Errorf("wouldBlock=yes: %d %s", code, b)
	}
	// Another org sees none of it.
	q := e.project("", "")
	ov2 := get[struct {
		WouldBlock struct{ Requests, Findings, Subjects int }
	}](e, q.api("/overview"), q.owner)
	if ov2.WouldBlock.Requests != 0 || ov2.WouldBlock.Findings != 0 || ov2.WouldBlock.Subjects != 0 {
		t.Errorf("other tenant: %+v", ov2.WouldBlock)
	}
	if f := e.findings(q, "wouldBlock=true"); len(f) != 0 {
		t.Errorf("other tenant findings: %+v", f)
	}
}

// Overrides equal to a rule's defaults are not stored.
func TestRuleOverrideNormalized(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	put := func(rule map[string]any) map[string]ruleConfig {
		t.Helper()
		if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60, "rules": map[string]any{"api_hammering": rule}}); code != 200 {
			t.Fatalf("policy: %d %s", code, b)
		}
		return get[struct {
			Settings struct{ Rules map[string]ruleConfig }
		}](e, p.papi("/policy"), p.owner).Settings.Rules
	}
	r := map[string]any{"action": "monitor", "limit": 20, "windowSeconds": 300, "blockSeconds": 0}
	r["severity"] = "medium" // the defaults, as the UI sends them back
	if s := put(r); len(s) != 0 {
		t.Errorf("defaults stored: %+v", s)
	}
	r["severity"] = "high"
	if s := put(r)["api_hammering"]; s.Severity != "high" || s.Action != "monitor" {
		t.Errorf("severity override: %+v", s)
	}
	r["severity"], r["action"] = "medium", "block"
	if s := put(r)["api_hammering"]; s.Action != "block" || !s.Enabled || s.Severity != "" {
		t.Errorf("action override: %+v", s)
	}
}

// A policy saved before rule actions keeps its behaviour: enforce mode blocks in the SDK, and with
// auto block on findings of high and critical rules (or an explicit autoBlock) block.
func TestLegacyPolicyActions(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO security.policies (project_id, mode, auto_block, rules) VALUES ($1, 'enforce', true, $2)`, p.id,
		map[string]any{"api_hammering": map[string]any{"enabled": true, "limit": 20, "windowSeconds": 300, "blockSeconds": 0, "autoBlock": true},
			"impossible_travel": map[string]any{"enabled": false, "limit": 2, "windowSeconds": 7200, "blockSeconds": 0}}); err != nil {
		t.Fatal(err)
	}
	rules := get[struct{ Rules map[string]ruleConfig }](e, p.papi("/policy"), p.owner).Rules
	for name, want := range map[string]string{"brute_force_ip": "block", "scanner": "block", "distributed_attack": "block",
		"api_hammering": "block", "new_country": "monitor", "impossible_travel": "off"} {
		if got := rules[name].Action; got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// The lists carry their own action: AI agents and reputation per category (block wins over
// monitor), the country lists one for both; a project counts as blocking once one setting blocks.
func TestListActions(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	auth := map[string]string{"Authorization": "Bearer " + p.key}
	doc := func() policyDoc {
		t.Helper()
		_, _, body := e.do("GET", "/ingest/security/v1/policy", auth, nil)
		var d policyDoc
		if err := json.Unmarshal(body, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := doc(); d.CountriesAction != "monitor" || !slices.Equal(d.MonitorAgents, agentCategories) || len(d.BlockAgents) != 0 {
		t.Fatalf("defaults: %+v", d)
	}
	code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60, "countriesAction": "deny", "monitorAgents": []string{"robots"}})
	var verr struct {
		Error struct{ Fields map[string]string }
	}
	_ = json.Unmarshal(b, &verr)
	if code != 422 || verr.Error.Fields["countriesAction"] == "" || verr.Error.Fields["monitorAgents"] == "" {
		t.Fatalf("validation: %d %s", code, b)
	}
	if ov := get[struct{ Enforce []string }](e, p.api("/overview"), p.owner); len(ov.Enforce) != 0 {
		t.Errorf("monitoring project counted as blocking: %+v", ov)
	}
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 60, "blockCountries": []string{"RU"}, "countriesAction": "block",
		"blockAgents": []string{"training"}, "monitorAgents": []string{"training", "search"}}); code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	d := doc()
	if d.CountriesAction != "block" || !slices.Equal(d.BlockCountries, []string{"RU"}) || !slices.Equal(d.BlockAgents, []string{"training"}) ||
		!slices.Equal(d.MonitorAgents, []string{"search"}) {
		t.Errorf("document: %+v", d)
	}
	if ov := get[struct{ Enforce []string }](e, p.api("/overview"), p.owner); !slices.Equal(ov.Enforce, []string{p.slug}) {
		t.Errorf("blocking project: %+v", ov)
	}
}

// Every rule's needs name existing coverage checks, and every entry names an existing rule.
func TestRuleNeeds(t *testing.T) {
	for name, keys := range ruleNeeds {
		if !slices.ContainsFunc(allRules(), func(r ruleInfo) bool { return r.Name == name }) {
			t.Errorf("ruleNeeds: unknown rule %q", name)
		}
		for _, k := range keys {
			if !slices.ContainsFunc(coverageChecks, func(c coverageCheck) bool { return c.Key == k }) {
				t.Errorf("ruleNeeds[%q]: unknown coverage check %q", name, k)
			}
		}
	}
	for _, r := range allRules() {
		if r.Name == "new_country" && !slices.Equal(r.Needs, []string{"login_succeeded"}) {
			t.Errorf("new_country needs = %v", r.Needs)
		}
	}
}

// SDKs before 0.5.0 read only the policy's mode: enforce while a rule they run is on block.
func TestLegacyMode(t *testing.T) {
	if got := legacyMode(map[string]ruleConfig{"brute_force_ip": {Action: "monitor"}, "api_hammering": {Action: "block"}}); got != "monitor" {
		t.Errorf("platform-only rule on block: %s, want monitor", got)
	}
	if got := legacyMode(map[string]ruleConfig{"brute_force_ip": {Action: "block"}}); got != "enforce" {
		t.Errorf("SDK rule on block: %s, want enforce", got)
	}
}
