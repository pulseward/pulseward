// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
)

// A rule with groupBy fires, cools down and resolves per group, names the group in notifications
// and history, and evaluates at most maxAlertGroups groups.
func TestAlertGroups(t *testing.T) {
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example")
	e := newEnv(t)
	n := &notes{}
	e.mod.deps.Notify = n
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	p := e.project()
	key := e.key(p, "observe")
	rules := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/alerts"
	send := func(method, path string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		code, _, out := e.do(method, path, map[string]string{"X-Test-User": p.owner, "Content-Type": "application/json"}, b)
		return code, out
	}
	create := func(in map[string]any) AlertRule {
		t.Helper()
		in["enabled"], in["op"], in["windowMinutes"], in["channels"] = true, ">=", 5, []string{"c1"}
		code, b := send("POST", rules, in)
		var out struct{ Rule AlertRule }
		if err := json.Unmarshal(b, &out); code != 201 || err != nil {
			t.Fatalf("create: %d %s", code, b)
		}
		return out.Rule
	}
	if code, b := send("POST", rules, map[string]any{"name": "x", "enabled": true, "signal": "logs", "op": ">", "threshold": 1, "windowMinutes": 5,
		"channels": []string{"c1"}, "groupBy": "bad key"}); code != 422 || !strings.Contains(string(b), `"groupBy"`) {
		t.Errorf("bad groupBy: %d %s", code, b)
	}

	errs := func(at time.Time, service string, k int) {
		var recs []*logspb.LogRecord
		for range k {
			recs = append(recs, logRecord(at, 17, "boom", nil))
		}
		e.export("/v1/logs", key, logsOf(service, "prod", recs...))
	}
	rule := create(map[string]any{"name": "Errors", "signal": "logs", "filters": "severity=error", "threshold": 2, "groupBy": "service.name"})
	now := time.Now()
	errs(now.Add(-time.Minute), "api", 3)
	errs(now.Add(-time.Minute), "web", 1)
	if err := e.mod.evaluateDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	got := n.take()
	if len(got) != 1 || got[0].Title != "Warning: Errors (service.name=api)" || got[0].DedupKey != "observe.alert:"+rule.ID+":api" ||
		got[0].Fields[0] != [2]string{"Group", "service.name=api"} || got[0].Data["group"] != "api" {
		t.Fatalf("api fires %+v", got)
	}
	list := func() AlertRule {
		t.Helper()
		var l struct{ Rules []AlertRule }
		code, b := send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts", nil)
		_ = json.Unmarshal(b, &l)
		for _, r := range l.Rules {
			if r.ID == rule.ID {
				return r
			}
		}
		t.Fatalf("list: %d %s", code, b)
		return AlertRule{}
	}
	if r := list(); r.State != "firing" || len(r.Groups) != 1 || r.Groups[0].Group != "api" || r.Groups[0].Level != "warning" || *r.LastValue != 3 {
		t.Errorf("listed %+v", r)
	}
	// web reaches the threshold later and fires on its own; api stays quiet in its cooldown.
	errs(now.Add(time.Minute), "web", 2)
	if err := e.mod.evaluateDue(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 1 || got[0].Title != "Warning: Errors (service.name=web)" {
		t.Errorf("web fires %+v", got)
	}
	// Out of the window both resolve, each with its own notification and history entry.
	if err := e.mod.evaluateDue(ctx, now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var resolved []string
	for _, x := range n.take() {
		if x.Event == "alert.resolved" {
			resolved = append(resolved, x.Data["group"].(string))
		}
	}
	if slices.Sort(resolved); strings.Join(resolved, ",") != "api,web" {
		t.Errorf("resolved %v", resolved)
	}
	if r := list(); r.State != "ok" || len(r.Groups) != 0 {
		t.Errorf("after resolve %+v", r)
	}
	var h struct{ Entries []AlertHistory }
	_, b := send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts/"+rule.ID+"/history", nil)
	_ = json.Unmarshal(b, &h)
	var kinds []string
	for _, x := range h.Entries {
		kinds = append(kinds, x.Kind+":"+x.Group)
	}
	if strings.Join(kinds, ",") != "resolved:web,resolved:api,firing:web,firing:api" && strings.Join(kinds, ",") != "resolved:api,resolved:web,firing:web,firing:api" {
		t.Errorf("history %v", kinds)
	}

	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET enabled = false WHERE id = $1`, rule.ID); err != nil {
		t.Fatal(err)
	}
	// The cap: 60 users with one error each, 50 evaluated and firing, 10 counted over.
	capRule := create(map[string]any{"name": "Per user", "signal": "logs", "filters": "service=cap", "threshold": 1, "groupBy": "user"})
	var recs []*logspb.LogRecord
	for i := range 60 {
		recs = append(recs, logRecord(now.Add(18*time.Minute), 17, "x", nil, str("user", fmt.Sprintf("u%02d", i))))
	}
	e.export("/v1/logs", key, logsOf("cap", "prod", recs...))
	if err := e.mod.evaluateDue(ctx, now.Add(21*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != maxAlertGroups {
		t.Errorf("capped notifications %d", len(got))
	}
	rule = capRule
	if r := list(); r.GroupsOver != 10 || len(r.Groups) != maxAlertGroups {
		t.Errorf("capped rule over %d groups %d", r.GroupsOver, len(r.Groups))
	}
	// The firing groups keep their slots: busier new groups stay over the cap instead of
	// pushing firing ones out (which would resolve them at a count of 0).
	recs = nil
	for i := 50; i < 60; i++ {
		for range 3 {
			recs = append(recs, logRecord(now.Add(19*time.Minute), 17, "x", nil, str("user", fmt.Sprintf("u%02d", i))))
		}
	}
	e.export("/v1/logs", key, logsOf("cap", "prod", recs...))
	if err := e.mod.evaluateDue(ctx, now.Add(22*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 0 {
		t.Errorf("busier groups changed firing ones: %+v", got)
	}
	if r := list(); r.GroupsOver != 10 || len(r.Groups) != maxAlertGroups || slices.ContainsFunc(r.Groups, func(g AlertGroup) bool { return g.Group >= "u50" }) {
		t.Errorf("kept groups: over %d %+v", r.GroupsOver, r.Groups)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET enabled = false WHERE id = $1`, capRule.ID); err != nil {
		t.Fatal(err)
	}

	// Metrics: per attribute, one host above the threshold.
	pts := []*metricspb.NumberDataPoint{
		{TimeUnixNano: ns(now.Add(-time.Minute)), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 90}, Attributes: []*commonpb.KeyValue{str("host", "a")}},
		{TimeUnixNano: ns(now.Add(-time.Minute)), Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: 10}, Attributes: []*commonpb.KeyValue{str("host", "b")}},
	}
	e.export("/v1/metrics", key, &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{Resource: testResource("api", "prod"),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "cpu", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: pts}}}}}}}}})
	if code, b := send("POST", rules, map[string]any{"name": "CPU", "enabled": true, "signal": "metrics", "metric": "cpu", "agg": "avg", "op": ">", "threshold": 50,
		"windowMinutes": 5, "channels": []string{"c1"}, "groupBy": "nope"}); code != 422 || !strings.Contains(string(b), "service.name, host") {
		t.Errorf("unknown metric attribute: %d %s", code, b)
	}
	rule = create(map[string]any{"name": "CPU", "signal": "metrics", "metric": "cpu", "agg": "avg", "threshold": 50, "groupBy": "host"})
	if err := e.mod.evaluateDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 1 || got[0].Title != "Warning: CPU (host=a)" || !strings.Contains(got[0].URL, "attr=host%3Da") {
		t.Errorf("metric groups %+v", got)
	}
	// Without data the group keeps firing (noData keep) for a day, then resolves with a
	// notification and a history entry and is forgotten.
	if err := e.mod.evaluateDue(ctx, now.Add(23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 0 || list().State != "firing" {
		t.Errorf("kept firing %+v", got)
	}
	if err := e.mod.evaluateDue(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 1 || got[0].Event != "alert.resolved" || got[0].Data["group"] != "a" {
		t.Errorf("forgotten group %+v", got)
	}
	if r := list(); r.State != "ok" || len(r.Groups) != 0 {
		t.Errorf("after forgetting %+v", r)
	}
	h.Entries = nil
	_, b = send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts/"+rule.ID+"/history", nil)
	if _ = json.Unmarshal(b, &h); len(h.Entries) == 0 || h.Entries[0].Kind != "resolved" || h.Entries[0].Group != "a" {
		t.Errorf("forgotten history %s", b)
	}
}

// Changing a grouped rule's condition resolves its firing groups (notified, in the history) before
// clearing them, a rename keeps them, deleting resolves too, and a long group value gets a hashed
// DedupKey.
func TestAlertGroupsResolveOnChange(t *testing.T) {
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example")
	e := newEnv(t)
	n := &notes{}
	e.mod.deps.Notify = n
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	p := e.project()
	key := e.key(p, "observe")
	rules := "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/observe/alerts"
	send := func(method, path string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		code, _, out := e.do(method, path, map[string]string{"X-Test-User": p.owner, "Content-Type": "application/json"}, b)
		return code, out
	}
	in := map[string]any{"name": "Errors", "enabled": true, "signal": "logs", "filters": "severity=error", "op": ">=", "threshold": 1,
		"windowMinutes": 5, "channels": []string{"c1"}, "groupBy": "user"}
	code, b := send("POST", rules, in)
	var out struct{ Rule AlertRule }
	if err := json.Unmarshal(b, &out); code != 201 || err != nil {
		t.Fatalf("create: %d %s", code, b)
	}
	rule := out.Rule
	long := strings.Repeat("u", 190) // attribute values may be cut at ingest, so stay short of that
	now := time.Now()
	e.export("/v1/logs", key, logsOf("api", "prod", logRecord(now.Add(-time.Minute), 17, "boom", nil, str("user", "a")),
		logRecord(now.Add(-time.Minute), 17, "boom", nil, str("user", long+"1")), logRecord(now.Add(-time.Minute), 17, "boom", nil, str("user", long+"2"))))
	if err := e.mod.evaluateDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, x := range n.take() {
		if len(x.DedupKey) > maxDedupKey+20 {
			t.Errorf("long DedupKey %d", len(x.DedupKey))
		}
		keys[x.DedupKey] = true
	}
	if len(keys) != 3 || !keys["observe.alert:"+rule.ID+":a"] {
		t.Fatalf("fired %v", keys)
	}
	groups := func() int {
		var c int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM observe.alert_groups WHERE rule_id = $1`, rule.ID).Scan(&c)
		return c
	}
	// A rename keeps the groups and sends nothing.
	in["name"] = "Errors per user"
	if code, b := send("PUT", rules+"/"+rule.ID, in); code != 200 {
		t.Fatalf("rename: %d %s", code, b)
	}
	if got := n.take(); len(got) != 0 || groups() != 3 {
		t.Fatalf("rename sent %+v, groups %d", got, groups())
	}
	// A new threshold resolves every firing group first.
	in["threshold"] = 5
	if code, b := send("PUT", rules+"/"+rule.ID, in); code != 200 {
		t.Fatalf("change: %d %s", code, b)
	}
	got := n.take()
	if len(got) != 3 || groups() != 0 {
		t.Fatalf("change sent %d, groups %d", len(got), groups())
	}
	for _, x := range got {
		if x.Event != "alert.resolved" || !keys[x.DedupKey] {
			t.Errorf("resolved %+v", x)
		}
	}
	var resolved int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM observe.alert_history WHERE rule_id = $1 AND kind = 'resolved'`, rule.ID).Scan(&resolved)
	if resolved != 3 {
		t.Errorf("history resolved %d", resolved)
	}
	// Deleting a firing rule resolves its groups too.
	in["threshold"] = 1
	send("PUT", rules+"/"+rule.ID, in)
	if err := e.mod.evaluateDue(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 3 {
		t.Fatalf("refired %d", len(got))
	}
	if code, b := send("DELETE", rules+"/"+rule.ID, nil); code != 204 {
		t.Fatalf("delete: %d %s", code, b)
	}
	if got := n.take(); len(got) != 3 || got[0].Event != "alert.resolved" {
		t.Fatalf("delete sent %+v", got)
	}
}
