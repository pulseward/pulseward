// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// With forMinutes a rule waits until its condition has held that long; one evaluation at which it
// does not hold starts over. Only no-data alerts and what already fires do not wait.
func TestAlertForTransition(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	high, low, warn := 9.0, 1.0, 5.0
	for _, c := range []struct {
		name, state, noData string
		since               *time.Time
		v                   *float64
		want, event         string
		pending             *time.Time
	}{
		{"starts to hold", "ok", "ok", nil, &high, "ok", "", &now},
		{"still waits", "ok", "ok", ago(3 * time.Minute), &high, "ok", "", ago(3 * time.Minute)},
		{"held long enough", "ok", "ok", ago(5 * time.Minute), &high, "firing", "alert.firing", nil},
		{"held long enough, evaluated a tick early", "ok", "ok", ago(5*time.Minute - alertTick/2), &high, "firing", "alert.firing", nil},
		{"dips", "ok", "ok", ago(4 * time.Minute), &low, "ok", "", nil},
		{"firing goes on", "firing", "ok", nil, &high, "firing", "", nil},
		{"resolves at once", "firing", "ok", nil, &low, "ok", "alert.resolved", nil},
		{"no data keeps waiting", "ok", "keep", ago(9 * time.Minute), nil, "ok", "", ago(9 * time.Minute)},
		{"no data alerts at once", "ok", "alert", ago(time.Minute), nil, "no_data", "alert.no_data", nil},
		{"data is back and high", "no_data", "alert", nil, &high, "ok", "alert.resolved", &now},
	} {
		r := AlertRule{State: c.state, NoData: c.noData, PendingSince: c.since, Op: ">", Threshold: &warn, CooldownMinutes: 30, ForMinutes: 5, LastFiredAt: ago(time.Minute)}
		if c.state == "firing" {
			r.Level, r.FiredLevel = "warning", "warning"
		}
		state, _, event, pending := transition(r, c.v, now)
		if state != c.want || event != c.event || (pending == nil) != (c.pending == nil) || (pending != nil && !pending.Equal(*c.pending)) {
			t.Errorf("%s: %s %q pending %v", c.name, state, event, pending)
		}
	}
}

func TestAlertFor(t *testing.T) {
	for _, groupBy := range []string{"", "service.name"} {
		t.Run("groupBy="+groupBy, func(t *testing.T) {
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
				"windowMinutes": 2, "channels": []string{"c1"}, "groupBy": groupBy, "forMinutes": 1441}
			if code, b := send("POST", rules, in); code != 422 || !strings.Contains(string(b), `"forMinutes"`) {
				t.Errorf("forMinutes 1441: %d %s", code, b)
			}
			in["forMinutes"] = 3
			code, b := send("POST", rules, in)
			var out struct{ Rule AlertRule }
			if err := json.Unmarshal(b, &out); code != 201 || err != nil || out.Rule.ForMinutes != 3 {
				t.Fatalf("create: %d %s", code, b)
			}
			rule := func() AlertRule {
				t.Helper()
				var l struct{ Rules []AlertRule }
				if code, b := send("GET", "/api/v1/orgs/"+p.org+"/observe/alerts", nil); code != 200 || json.Unmarshal(b, &l) != nil || len(l.Rules) != 1 {
					t.Fatalf("list: %d %s", code, b)
				}
				return l.Rules[0]
			}
			history := func() (c int) {
				_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM observe.alert_history WHERE rule_id = $1`, out.Rule.ID).Scan(&c)
				return c
			}
			start := time.Now()
			at := func(m int) time.Time { return start.Add(time.Duration(m) * time.Minute) }
			boom := func(m int) {
				e.export("/v1/logs", key, logsOf("api", "prod", logRecord(at(m).Add(-30*time.Second), 17, "boom", nil)))
			}
			eval := func(m int) []string {
				t.Helper()
				if err := e.mod.evaluateDue(ctx, at(m)); err != nil {
					t.Fatal(err)
				}
				var events []string
				for _, x := range n.take() {
					events = append(events, x.Event)
				}
				return events
			}
			// A spike shorter than 3 minutes stays quiet.
			boom(0)
			if got := eval(0); got != nil {
				t.Fatalf("spike sent %v", got)
			}
			if r := rule(); r.State != "ok" || r.PendingSince == nil || len(r.Groups) != 0 || history() != 0 {
				t.Fatalf("pending %+v, history %d", r, history())
			}
			if got := eval(3); got != nil { // the log left the window
				t.Fatalf("after the spike %v", got)
			}
			if r := rule(); r.State != "ok" || r.PendingSince != nil {
				t.Fatalf("spike over %+v", r)
			}
			// Held for 3 minutes: fires once. An edit of the name meanwhile keeps the wait.
			for m := 4; m <= 7; m++ {
				boom(m)
				got := eval(m)
				if want := map[bool]string{true: "alert.firing"}[m == 7]; strings.Join(got, ",") != want {
					t.Fatalf("minute %d sent %v", m, got)
				}
				if m == 5 {
					in["name"] = "Errors renamed"
					if code, b := send("PUT", rules+"/"+out.Rule.ID, in); code != 200 {
						t.Fatalf("rename: %d %s", code, b)
					}
				}
			}
			if r := rule(); r.State != "firing" || r.PendingSince != nil || history() != 1 {
				t.Fatalf("firing %+v, history %d", r, history())
			}
			if got := eval(10); strings.Join(got, ",") != "alert.resolved" {
				t.Fatalf("resolve sent %v", got)
			}
			// A changed condition ends the wait without a word.
			boom(11)
			eval(11)
			in["threshold"] = 2
			if code, b := send("PUT", rules+"/"+out.Rule.ID, in); code != 200 {
				t.Fatalf("change: %d %s", code, b)
			}
			if r := rule(); r.PendingSince != nil || len(n.take()) != 0 || history() != 2 {
				t.Fatalf("change while pending %+v, history %d", r, history())
			}
		})
	}
}
