// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// TestAlertLevels: threshold validation, warning -> critical -> warning -> resolved with
// notification severities and the history (paging, tenant isolation, pruning).
func TestAlertLevels(t *testing.T) {
	e := newEnv(t)
	n := &notes{}
	e.mod.deps.Notify = n
	p, other := e.project(), e.project()
	key := e.key(p, "observe")
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	send := func(body any) (int, []byte) {
		b, _ := json.Marshal(body)
		code, _, out := e.do("POST", "/api/v1/orgs/"+p.org+"/projects/"+p.slug+"/observe/alerts", map[string]string{"X-Test-User": p.owner, "Content-Type": "application/json"}, b)
		return code, out
	}
	in := func(extra map[string]any) map[string]any {
		x := map[string]any{"name": "Errors", "enabled": true, "signal": "logs", "filters": "severity=error", "op": ">=", "windowMinutes": 5, "channels": []string{"c1"}}
		for k, v := range extra {
			x[k] = v
		}
		return x
	}
	for field, body := range map[string]map[string]any{
		"threshold": in(nil),
		"critical":  in(map[string]any{"threshold": 5, "critical": 5}),
	} {
		if code, b := send(body); code != 422 || !strings.Contains(string(b), `"`+field+`"`) {
			t.Errorf("invalid %s: %d %s", field, code, b)
		}
	}
	if code, b := send(in(map[string]any{"op": "<", "threshold": 5, "critical": 6})); code != 422 || !strings.Contains(string(b), "below the warning") {
		t.Errorf("critical above warning for <: %d %s", code, b)
	}
	code, b := send(in(map[string]any{"threshold": 2, "critical": 4}))
	var created struct{ Rule AlertRule }
	_ = json.Unmarshal(b, &created)
	if code != 201 || created.Rule.Critical == nil || *created.Rule.Critical != 4 || *created.Rule.Threshold != 2 {
		t.Fatalf("create: %d %s", code, b)
	}
	id := created.Rule.ID

	now := time.Now().Truncate(time.Second)
	logs := func(at time.Time, k int) {
		var recs []*logspb.LogRecord
		for i := range k {
			recs = append(recs, logRecord(at, 17, fmt.Sprint("boom ", i), nil))
		}
		e.export("/v1/logs", key, logsOf("api", "prod", recs...))
	}
	eval := func(at time.Time) []kernel.Notification {
		t.Helper()
		if err := e.mod.evaluateDue(ctx, at); err != nil {
			t.Fatal(err)
		}
		return n.take()
	}
	// 2 errors: warning.
	logs(now.Add(-time.Minute), 2)
	if got := eval(now); len(got) != 1 || got[0].Severity != kernel.SeverityWarning || got[0].Title != "Warning: Errors" || !strings.Contains(got[0].Body, "warning >= 2") {
		t.Fatalf("warning %+v", got)
	}
	// 2 more within the window: 4 = critical, notified at once despite the cooldown.
	logs(now.Add(30*time.Second), 2)
	if got := eval(now.Add(time.Minute)); len(got) != 1 || got[0].Event != "alert.escalated" || got[0].Severity != kernel.SeverityCritical ||
		got[0].Fields[0] != [2]string{"Level", "critical"} || !strings.Contains(got[0].Body, "critical >= 4") {
		t.Fatalf("escalated %+v", got)
	}
	// The first two leave the window: back to warning, quietly; then all leave: resolved.
	if got := eval(now.Add(4*time.Minute + 45*time.Second)); len(got) != 0 {
		t.Fatalf("deescalation notified %+v", got)
	}
	var level string
	if err := e.pool.QueryRow(ctx, `SELECT level FROM observe.alert_rules WHERE id = $1`, id).Scan(&level); err != nil || level != "warning" {
		t.Errorf("level after the dip: %q %v", level, err)
	}
	if got := eval(now.Add(10 * time.Minute)); len(got) != 1 || got[0].Event != "alert.resolved" {
		t.Fatalf("resolved %+v", got)
	}

	type page struct {
		Entries    []AlertHistory
		NextCursor *string
	}
	hist := "/alerts/" + id + "/history"
	var kinds []string
	for path := hist + "?limit=3"; ; {
		pg := get[page](e, p, path)
		for _, h := range pg.Entries {
			kinds = append(kinds, h.Kind+":"+h.Level)
		}
		if pg.NextCursor == nil {
			break
		}
		path = hist + "?limit=3&cursor=" + *pg.NextCursor
	}
	if strings.Join(kinds, ",") != "resolved:,deescalated:warning,escalated:critical,firing:warning" {
		t.Errorf("history %v", kinds)
	}
	if pg := get[page](e, p, hist+"?limit=1"); len(pg.Entries) != 1 || pg.Entries[0].Value == nil || *pg.Entries[0].Value != 0 {
		t.Errorf("resolved entry %+v", pg.Entries)
	}
	if pg := get[page](e, p, hist+"?limit=4"); len(pg.Entries) != 4 || pg.Entries[2].Threshold == nil || *pg.Entries[2].Threshold != 4 {
		t.Errorf("escalated threshold %+v", pg.Entries)
	}
	if code, _, _ := e.do("GET", "/api/v1/orgs/"+other.org+"/observe"+hist, map[string]string{"X-Test-User": other.owner}, nil); code != 404 {
		t.Errorf("other org reads the history: %d", code)
	}
	if code, _, _ := e.do("GET", p.api(hist), map[string]string{"X-Test-User": e.member(p, "viewer")}, nil); code != 200 {
		t.Errorf("viewer reads the history: %d", code)
	}

	// Pruning: entries older than 90 days and beyond 500 per rule go.
	if _, err := e.pool.Exec(ctx, `INSERT INTO observe.alert_history (rule_id, project_id, at, kind)
		SELECT $1, $2, $3::timestamptz - make_interval(secs => g), 'firing' FROM generate_series(1, 510) g`, id, p.id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO observe.alert_history (rule_id, project_id, at, kind) VALUES ($1, $2, $3, 'resolved')`, id, p.id, now.AddDate(0, 0, -91)); err != nil {
		t.Fatal(err)
	}
	if err := e.mod.pruneAlertHistory(ctx, now); err != nil {
		t.Fatal(err)
	}
	var count int
	var oldest time.Time
	if err := e.pool.QueryRow(ctx, `SELECT count(*), min(at) FROM observe.alert_history WHERE rule_id = $1`, id).Scan(&count, &oldest); err != nil ||
		count != 500 || oldest.Before(now.Add(-time.Hour)) {
		t.Errorf("pruned: %d %v %v", count, oldest, err)
	}
}
