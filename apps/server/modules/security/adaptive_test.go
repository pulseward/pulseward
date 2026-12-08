// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// failing is a mix of event types that count toward probing or (direct) scanner, on route /r<i>.
func failing(ip string, i int) map[string]any {
	types := []string{"access.not_found", "access.denied", "access.unauthenticated", "input.rejected", "access.scanner"}
	return ev(types[i%len(types)], map[string]any{"ip": ip, "route": fmt.Sprintf("/r%d", i)})
}

func TestAdaptiveProbingCatalog(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	var got *ruleInfo
	for _, r := range get[struct{ Rules []ruleInfo }](e, p.api("/detection-rules"), p.owner).Rules {
		if r.Name == "adaptive_probing" {
			got = &r
		}
	}
	if got == nil || got.Title != "Rapid probing of many endpoints" || got.Severity != "high" || got.Where != "both" ||
		got.Default.Limit != 15 || got.Default.WindowSeconds != 120 || got.Default.BlockSeconds != 3600 || !got.Default.Enabled {
		t.Fatalf("catalog entry: %+v", got)
	}
}

func TestAdaptiveProbing(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	// 14 distinct routes (one repeated), embedded scanner hits, would-block reports, detections and
	// events without a route do not count.
	const ip = "203.0.113.150"
	for i := range 14 {
		e.send(p, failing(ip, i))
	}
	e.send(p, failing(ip, 3), failing(ip, 3),
		ev("access.scanner", map[string]any{"ip": ip, "route": "/emb", "attributes": map[string]any{"embedded": true}}),
		ev(wouldBlockType, map[string]any{"ip": ip, "route": "/wb", "attributes": map[string]any{"rule": "probing", "subjectKind": "ip", "count": 1}}),
		ev("detection.probing", map[string]any{"ip": ip, "route": "/det", "outcome": "denied"}),
		ev("access.denied", map[string]any{"ip": ip}))
	if f := e.findings(p, "rule=adaptive_probing"); len(f) != 0 {
		t.Fatalf("14 distinct routes raised: %+v", f)
	}
	e.send(p, failing(ip, 14))
	f := e.findings(p, "rule=adaptive_probing")
	if len(f) != 1 || f[0].Severity != "high" {
		t.Fatalf("15 distinct routes: %+v", f)
	}
}

// Signed-in users and the SDK adapters' automatic 401/403 reports are no recon.
func TestAdaptiveProbingIgnoresActorsAndAutoReports(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	var signedIn, auto []map[string]any
	for i := range 15 {
		signedIn = append(signedIn, ev("access.denied", map[string]any{"ip": "203.0.113.160", "route": fmt.Sprintf("/s%d", i), "actor": map[string]any{"id": "u1"}}))
		auto = append(auto, ev("access.unauthenticated", map[string]any{"ip": "203.0.113.161", "route": fmt.Sprintf("/a%d", i), "attributes": map[string]any{"auto": true}}))
	}
	e.send(p, signedIn...)
	e.send(p, auto...)
	// One anonymous manual event per IP passes Match and queues a check, so the SQL twin decides:
	// without its actor and auto filters the window would hold 16 distinct routes.
	e.send(p, ev("access.denied", map[string]any{"ip": "203.0.113.160", "route": "/s-new"}),
		ev("access.unauthenticated", map[string]any{"ip": "203.0.113.161", "route": "/a-new"}))
	if f := e.findings(p, "rule=adaptive_probing"); len(f) != 0 {
		t.Fatalf("raised: %+v", f)
	}
}

func TestAdaptiveProbingAutoBlock(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 15, "rules": blockRules("adaptive_probing")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const ip = "203.0.113.151"
	var evs []map[string]any
	for i := range 15 {
		evs = append(evs, ev("access.not_found", map[string]any{"ip": ip, "route": fmt.Sprintf("/n%d", i)}))
	}
	e.send(p, evs...)
	acts := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions
	for _, a := range acts {
		if a.Value == ip && a.Type == "block" {
			return
		}
	}
	t.Fatalf("no block for %s: %+v", ip, acts)
}

// A cross-site page can make visitors' browsers load unknown URLs: embedded not_found, denied and
// the like never count (the SQL twin decides once one real event queues a check).
func TestAdaptiveProbingIgnoresEmbedded(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	const ip = "203.0.113.170"
	var emb []map[string]any
	for i := range 15 {
		f := failing(ip, i)
		f["attributes"] = map[string]any{"embedded": true}
		emb = append(emb, f)
	}
	e.send(p, emb...)
	e.send(p, ev("access.not_found", map[string]any{"ip": ip, "route": "/real"}))
	if f := e.findings(p, "rule=adaptive_probing"); len(f) != 0 {
		t.Fatalf("raised: %+v", f)
	}
}

// A check that runs after later events were stored already counts them: the check those events
// queued must not add them a second time.
func TestFindingEventCountOverlappingChecks(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	e.stop()
	const ip = "203.0.113.180"
	batch := func(from, to int) []map[string]any {
		var evs []map[string]any
		for i := from; i < to; i++ {
			evs = append(evs, ev("access.not_found", map[string]any{"ip": ip, "route": fmt.Sprintf("/c%d", i)}))
		}
		return evs
	}
	takeAll := func() (jobs []*detectJob) {
		for len(e.mod.det.keys) > 0 {
			jobs = append(jobs, e.mod.det.take(<-e.mod.det.keys))
		}
		return jobs
	}
	e.send(p, batch(0, 15)...)
	first := takeAll() // taken by a worker, not yet run
	e.send(p, batch(15, 20)...)
	for _, j := range append(first, takeAll()...) {
		e.mod.runCheck(context.Background(), j)
	}
	if f := e.findings(p, "rule=adaptive_probing"); len(f) != 1 || f[0].EventCount != 20 {
		t.Fatalf("findings: %+v", f)
	}
}

// Embedded scanner and failing hits (Sec-Fetch headers a scanner can fake) count toward
// cross_site_probing, which raises a finding but never blocks: a third-party page can cause them.
func TestCrossSiteProbing(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	if code, b := e.putPolicy(p, map[string]any{"rules": blockRules("cross_site_probing")}); code != 422 || !strings.Contains(string(b), "rules.cross_site_probing.action") {
		t.Fatalf("block accepted: %d %s", code, b)
	}
	if code, b := e.putPolicy(p, map[string]any{"autoBlockMinutes": 15, "rules": blockRules("scanner", "adaptive_probing")}); code != 200 {
		t.Fatalf("policy: %d %s", code, b)
	}
	const ip = "203.0.113.190"
	var emb []map[string]any
	for i := range 30 {
		f := failing(ip, i)
		f["attributes"] = map[string]any{"embedded": true}
		emb = append(emb, f)
	}
	e.send(p, emb[:29]...)
	if f := e.findings(p, "rule=cross_site_probing"); len(f) != 0 {
		t.Fatalf("29 raised: %+v", f)
	}
	e.send(p, emb[29])
	if f := e.findings(p, "rule=cross_site_probing"); len(f) != 1 || f[0].Severity != "medium" {
		t.Fatalf("30 embedded hits: %+v", f)
	}
	if f := e.findings(p, "rule=scanner"); len(f) != 0 {
		t.Fatalf("scanner counted embedded hits: %+v", f)
	}
	for _, a := range get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions {
		if a.Value == ip {
			t.Fatalf("blocked: %+v", a)
		}
	}
	rules := get[struct{ Rules map[string]ruleConfig }](e, p.papi("/policy"), p.owner).Rules
	if rules["cross_site_probing"].Action != "monitor" {
		t.Fatalf("action: %+v", rules["cross_site_probing"])
	}
}
