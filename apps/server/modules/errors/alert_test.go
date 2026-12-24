// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// fakeNotifier records notifications; valid maps channel ID -> org ID.
type fakeNotifier struct {
	mu       sync.Mutex
	valid    map[string]string
	sent     []sentNote
	imported []string // "<org> <name> <type> <url>"
}

type sentNote struct {
	org      kernel.Org
	channels []string
	n        kernel.Notification
}

func (f *fakeNotifier) Notify(_ context.Context, org kernel.Org, ids []string, n kernel.Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentNote{org, ids, n})
	return nil
}

func (f *fakeNotifier) ValidChannels(_ context.Context, org kernel.Org, ids []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var unknown []string
	for _, id := range ids {
		if f.valid[id] != org.ID {
			unknown = append(unknown, id)
		}
	}
	return unknown, nil
}

func (f *fakeNotifier) ImportWebhook(_ context.Context, org kernel.Org, name, typ, url string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imported = append(f.imported, org.ID+" "+name+" "+typ+" "+url)
	id := newUUID()
	f.valid[id] = org.ID
	return id, nil
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// events returns the event names notified to org, in order.
func (f *fakeNotifier) events(org string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sent {
		if s.org.ID == org {
			out = append(out, s.n.Event)
		}
	}
	return out
}

func (f *fakeNotifier) last() sentNote {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent[len(f.sent)-1]
}

// channel registers a channel of o with the fake notifier.
func (e *apiEnv) channel(o apiOrg) string {
	id := newUUID()
	e.ntf.mu.Lock()
	e.ntf.valid[id] = o.id
	e.ntf.mu.Unlock()
	return id
}

func alertsBase(o apiOrg) string { return "/api/v1/orgs/" + o.slug + "/errors/alerts" }

func (e *apiEnv) ingestKey(o apiOrg, project string) string {
	e.t.Helper()
	var r struct{ Secret string }
	_ = json.Unmarshal(e.want("POST", "/api/v1/orgs/"+o.slug+"/projects/"+project+"/keys", o.owner,
		map[string]string{"name": "k", "module": "errors"}, 201), &r)
	return r.Secret
}

func (e *apiEnv) ingest(key string, event map[string]any) {
	e.t.Helper()
	req := httptest.NewRequest("POST", envelopePath, bytes.NewReader(envelopeOf(event)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+key)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		e.t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
}

func (e *apiEnv) createRule(o apiOrg, body map[string]any) ruleJSON {
	e.t.Helper()
	var r struct{ Rule ruleJSON }
	if err := json.Unmarshal(e.want("POST", alertsBase(o)+"/rules", o.owner, body, 201), &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Rule
}

func (a *apiAudit) json() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(a.events)
	return string(b)
}

func rule(name string, channel string, triggers ...map[string]any) map[string]any {
	return map[string]any{"name": name, "enabled": true, "triggers": triggers, "channels": []string{channel}}
}

func trig(typ string, kv ...any) map[string]any {
	t := map[string]any{"type": typ}
	for i := 0; i+1 < len(kv); i += 2 {
		t[kv[i].(string)] = kv[i+1]
	}
	return t
}

// alertEnv is an env with one org (projects web and api), an ingest key for web and a channel.
type alertEnv struct {
	*apiEnv
	o       apiOrg
	key, ch string
	webID   string
	seen    int
}

func newAlertEnv(t *testing.T) *alertEnv {
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example/")
	e := newAPIEnv(t)
	o := e.org("web", "api")
	return &alertEnv{apiEnv: e, o: o, key: e.ingestKey(o, "web"), ch: e.channel(o), webID: o.projects["web"]}
}

// expect checks the event names notified to the org since the last expect.
func (a *alertEnv) expect(t *testing.T, what string, want ...string) {
	t.Helper()
	all := a.ntf.events(a.o.id)
	got := all[a.seen:]
	a.seen = len(all)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s: notified %v, want %v", what, got, want)
	}
}

func n(i int) string { return strconv.Itoa(i) }

func TestAlertNewRegressionAndActions(t *testing.T) {
	a := newAlertEnv(t)
	assignee := a.member(a.o, kernel.RoleMember)
	body := rule("New and regressions", a.ch, trig("new_issue"), trig("regression"))
	body["issueCooldownMinutes"] = 1
	body["assignTo"] = assignee
	r := a.createRule(a.o, body)
	if r.IssueCooldownMinutes != 1 || len(r.Projects) != 0 || r.Channels[0] != a.ch {
		t.Fatalf("rule: %+v", r)
	}
	a.ingest(a.key, ev("TypeError", "boom", map[string]any{"environment": "production", "release": "1.0"}))
	a.expect(t, "new", "issue.new_issue")
	last := a.ntf.last()
	if last.channels[0] != a.ch || last.n.Source != "errors" || last.n.Severity != kernel.SeverityError || last.n.Project.Slug != "web" ||
		last.n.URL != "https://pw.example/"+a.o.slug+"/errors/issues/WEB-1" || !strings.HasPrefix(last.n.Title, "New issue WEB-1: TypeError: boom") {
		t.Fatalf("notification: %+v", last.n)
	}
	if last.n.Data["issue"].(map[string]any)["shortId"] != "WEB-1" || last.n.Data["event"].(map[string]any)["release"] != "1.0" {
		t.Fatalf("data: %+v", last.n.Data)
	}
	var assigned *string
	_ = a.pool.QueryRow(context.Background(), `SELECT assignee_id::text FROM errors.issues WHERE project_id = $1 AND number = 1`, a.webID).Scan(&assigned)
	if assigned == nil || *assigned != assignee {
		t.Fatalf("assign action: %v", assigned)
	}

	a.ingest(a.key, ev("TypeError", "boom", nil)) // same issue, not new
	a.expect(t, "repeat")
	a.want("PATCH", a.o.base("web")+"/issues/1", a.o.owner, map[string]string{"status": "resolved"}, 200)
	a.exec(`UPDATE errors.alert_state SET fired_at = now() - interval '2 minutes'`)
	a.ingest(a.key, ev("TypeError", "boom", nil))
	a.expect(t, "regression", "issue.regression")
	a.want("PATCH", a.o.base("web")+"/issues/1", a.o.owner, map[string]string{"status": "ignored"}, 200)
	a.exec(`UPDATE errors.alert_state SET fired_at = now() - interval '2 minutes'`)
	a.ingest(a.key, ev("TypeError", "boom", nil))
	a.expect(t, "ignored issue")

	// Disabled and muted rules fire nothing; unmuting restores them.
	body["enabled"] = false
	a.want("PUT", alertsBase(a.o)+"/rules/"+r.ID, a.o.owner, body, 200)
	a.ingest(a.key, ev("RangeError", "disabled", nil))
	a.expect(t, "disabled")
	body["enabled"] = true
	a.want("PUT", alertsBase(a.o)+"/rules/"+r.ID, a.o.owner, body, 200)
	var muted struct{ Rule ruleJSON }
	_ = json.Unmarshal(a.want("POST", alertsBase(a.o)+"/rules/"+r.ID+"/mute", a.o.owner, map[string]int{"minutes": 60}, 200), &muted)
	if muted.Rule.MutedUntil == nil || !strings.Contains(a.aud.json(), "errors.alert_rule.muted") {
		t.Fatal("not muted")
	}
	a.ingest(a.key, ev("RangeError", "muted", nil))
	a.expect(t, "muted")
	a.want("POST", alertsBase(a.o)+"/rules/"+r.ID+"/mute", a.o.owner, map[string]int{"minutes": 0}, 200)
	a.ingest(a.key, ev("EvalError", "unmuted", nil))
	a.expect(t, "unmuted", "issue.new_issue")

	// Rule cooldown: at most once per 60 minutes for the whole rule.
	body["cooldownMinutes"] = 60
	a.want("PUT", alertsBase(a.o)+"/rules/"+r.ID, a.o.owner, body, 200)
	a.ingest(a.key, ev("SyntaxError", "cooling", nil))
	a.expect(t, "rule cooldown")
	a.exec(`UPDATE errors.alert_rules SET last_fired_at = now() - interval '61 minutes' WHERE id = $1`, r.ID)
	a.ingest(a.key, ev("URIError", "cooled", nil))
	a.expect(t, "after the rule cooldown", "issue.new_issue")

	// Another org's events never reach this org's rules, and the other way round.
	other := a.org("web")
	a.ingest(a.ingestKey(other, "web"), ev("TypeError", "theirs", nil))
	a.expect(t, "other org")
	if got := a.ntf.events(other.id); len(got) != 0 {
		t.Fatalf("other org notified: %v", got)
	}
}

func TestAlertFrequencyUsersEscalating(t *testing.T) {
	a := newAlertEnv(t)
	prod := map[string]any{"environment": "production"}
	body := rule("Hot", a.ch, trig("frequency", "count", 2, "minutes", 10))
	body["filters"] = map[string]any{"environment": "production", "minLevel": "error"}
	r := a.createRule(a.o, body)
	a.ingest(a.key, ev("TypeError", "hot", prod))
	a.ingest(a.key, ev("TypeError", "hot", prod))
	a.ingest(a.key, ev("TypeError", "hot", map[string]any{"environment": "staging"}))                        // not counted
	a.ingest(a.key, ev("TypeError", "hot", map[string]any{"environment": "production", "level": "warning"})) // not counted
	a.expect(t, "below the threshold")
	a.ingest(a.key, ev("TypeError", "hot", prod)) // the third matching event in 10 minutes
	a.expect(t, "frequency", "issue.frequency")
	if last := a.ntf.last().n; !strings.Contains(last.Body, "more than 2 events in 10 min") {
		t.Fatalf("body: %q", last.Body)
	}
	a.ingest(a.key, ev("TypeError", "hot", prod))
	a.expect(t, "issue cooldown (default 30 min)")
	a.exec(`UPDATE errors.alert_state SET fired_at = now() - interval '31 minutes' WHERE rule_id = $1`, r.ID)
	a.ingest(a.key, ev("TypeError", "hot", prod))
	a.expect(t, "after the issue cooldown", "issue.frequency")
	// Old events do not count.
	a.ingest(a.key, ev("RangeError", "cold", prod))
	a.exec(`UPDATE errors.events SET timestamp = now() - interval '1 hour' WHERE project_id = $1`, a.webID)
	a.ingest(a.key, ev("RangeError", "cold", prod))
	a.ingest(a.key, ev("RangeError", "cold", prod))
	a.expect(t, "events outside the window")
	a.want("DELETE", alertsBase(a.o)+"/rules/"+r.ID, a.o.owner, nil, 204)

	// Unique users: more than 1 user in 10 minutes.
	a.createRule(a.o, rule("Users", a.ch, trig("users", "count", 1, "minutes", 10)))
	user := func(id string) map[string]any { return map[string]any{"user": map[string]any{"id": id}} }
	a.ingest(a.key, ev("UserError", "u", user("u1")))
	a.ingest(a.key, ev("UserError", "u", user("u1")))
	a.expect(t, "one user")
	a.ingest(a.key, ev("UserError", "u", user("u2")))
	a.expect(t, "two users", "issue.users")
	var same bool
	if err := a.pool.QueryRow(context.Background(), `SELECT bool_and(e.user_key IS NOT NULL AND EXISTS (SELECT 1 FROM errors.issue_users u
		WHERE u.issue_id = e.issue_id AND u.user_key = e.user_key)) FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
		WHERE i.project_id = $1 AND i.type = 'UserError'`, a.webID).Scan(&same); err != nil || !same {
		t.Fatalf("event user keys: %v %v", same, err)
	}

	// Escalating: an ignored issue with more than 2 events in 10 minutes.
	a.createRule(a.o, rule("Escalating", a.ch, trig("escalating", "count", 2, "minutes", 10)))
	a.ingest(a.key, ev("IgnoredError", "i", nil))
	a.expect(t, "a new issue is not escalating")
	var number int
	_ = a.pool.QueryRow(context.Background(), `SELECT number FROM errors.issues WHERE project_id = $1 AND type = 'IgnoredError'`, a.webID).Scan(&number)
	a.want("PATCH", a.o.base("web")+"/issues/"+n(number), a.o.owner, map[string]string{"status": "ignored"}, 200)
	a.ingest(a.key, ev("IgnoredError", "i", nil))
	a.expect(t, "ignored, 2 events")
	a.ingest(a.key, ev("IgnoredError", "i", nil))
	a.expect(t, "ignored, 3 events", "issue.escalating")
}

func TestAlertNewReleaseAndFilters(t *testing.T) {
	a := newAlertEnv(t)
	body := rule("Release", a.ch, trig("new_release"))
	body["issueCooldownMinutes"] = 1
	a.createRule(a.o, body)
	rel := func(v string) map[string]any { return map[string]any{"release": v} }
	a.ingest(a.key, ev("TypeError", "r", rel("1.0")))
	a.expect(t, "first release", "issue.new_release")
	if title := a.ntf.last().n.Title; !strings.HasPrefix(title, "Issue in release 1.0 WEB-1") {
		t.Fatalf("title %q", title)
	}
	a.exec(`UPDATE errors.alert_state SET fired_at = now() - interval '2 minutes'`)
	a.ingest(a.key, ev("TypeError", "r", rel("1.0")))
	a.expect(t, "same release")
	a.ingest(a.key, ev("TypeError", "r", rel("1.1")))
	a.expect(t, "next release", "issue.new_release")
	a.exec(`UPDATE errors.alert_state SET fired_at = now() - interval '2 minutes'`)
	a.ingest(a.key, ev("TypeError", "r", rel("1.0"))) // back to a release it was seen in
	a.expect(t, "old release again")
	a.exec(`DELETE FROM errors.alert_rules WHERE org_id = $1`, a.o.id)

	// Each filter on a new-issue rule: a miss, then a match (distinct exception types make distinct issues).
	cases := []struct {
		name        string
		filters     map[string]any
		match, miss map[string]any
	}{
		{"environment", map[string]any{"environment": "production"}, map[string]any{"environment": "production"}, map[string]any{"environment": "staging"}},
		{"level", map[string]any{"minLevel": "error"}, map[string]any{"level": "fatal"}, map[string]any{"level": "warning"}},
		{"release", map[string]any{"release": "2.0"}, rel("2.0"), rel("2.1")},
		{"tag value", map[string]any{"tags": []any{map[string]any{"key": "feature", "value": "checkout"}}},
			map[string]any{"tags": map[string]any{"feature": "checkout"}}, map[string]any{"tags": map[string]any{"feature": "search"}}},
		{"tag set", map[string]any{"tags": []any{map[string]any{"key": "tenant"}}},
			map[string]any{"tags": map[string]any{"tenant": "a"}}, map[string]any{"tags": map[string]any{"other": "a"}}},
		{"derived tag", map[string]any{"tags": []any{map[string]any{"key": "user", "value": "id:u7"}}},
			map[string]any{"user": map[string]any{"id": "u7"}}, map[string]any{"user": map[string]any{"id": "u8"}}},
		{"contains", map[string]any{"contains": "PAYMENT"}, nil, nil},
	}
	for i, c := range cases {
		r := a.createRule(a.o, map[string]any{"name": c.name, "enabled": true, "triggers": []any{trig("new_issue")}, "channels": []string{a.ch},
			"filters": c.filters})
		miss, hit := ev("Miss"+n(i), "x", c.miss), ev("Hit"+n(i), "x", c.match)
		if c.name == "contains" {
			miss, hit = ev("Miss"+n(i), "other", nil), ev("Hit"+n(i), "payment failed", nil)
		}
		a.ingest(a.key, miss)
		a.expect(t, c.name+" miss")
		a.ingest(a.key, hit)
		a.expect(t, c.name+" match", "issue.new_issue")
		a.want("DELETE", alertsBase(a.o)+"/rules/"+r.ID, a.o.owner, nil, 204)
	}

	// Release "latest": only events of the project's newest release.
	a.createRule(a.o, map[string]any{"name": "latest", "enabled": true, "triggers": []any{trig("new_issue")}, "channels": []string{a.ch},
		"filters": map[string]any{"release": "latest"}})
	a.ingest(a.key, ev("Old", "x", rel("2.1"))) // 2.0 was first seen after 2.1
	a.expect(t, "older release")
	a.ingest(a.key, ev("Newest", "x", rel("3.0")))
	a.expect(t, "latest release", "issue.new_issue")
	a.exec(`DELETE FROM errors.alert_rules WHERE org_id = $1`, a.o.id)

	// Issue type and assignment, and the project filter.
	a.createRule(a.o, map[string]any{"name": "type", "enabled": true, "triggers": []any{trig("new_issue")}, "channels": []string{a.ch},
		"filters": map[string]any{"issueType": "KeyError", "assigned": "unassigned"}, "projects": []string{"web"}})
	a.ingest(a.key, ev("ValueError", "x", nil))
	a.expect(t, "other type")
	a.ingest(a.key, ev("KeyError", "x", nil))
	a.expect(t, "type", "issue.new_issue")
	a.exec(`DELETE FROM errors.alert_rules WHERE org_id = $1`, a.o.id)
	a.createRule(a.o, map[string]any{"name": "api only", "enabled": true, "triggers": []any{trig("new_issue")}, "channels": []string{a.ch},
		"projects": []string{"api"}})
	a.ingest(a.key, ev("ApiOnly", "x", nil))
	a.expect(t, "project filter")
	a.ingest(a.ingestKey(a.o, "api"), ev("ApiOnly", "x", nil))
	a.expect(t, "project filter match", "issue.new_issue")
}

func TestAlertPeriodic(t *testing.T) {
	a := newAlertEnv(t)
	ctx := context.Background()
	vol := a.createRule(a.o, rule("Volume", a.ch, trig("volume", "count", 3, "minutes", 10)))
	for range 3 {
		a.ingest(a.key, ev("VolError", "v", nil))
	}
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "3 events")
	a.ingest(a.key, ev("VolError", "v", nil))
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "4 events", "errors.volume")
	if last := a.ntf.last().n; !strings.HasPrefix(last.Title, "Error volume: 4 events in 10 min") || last.Project != nil {
		t.Fatalf("volume notification: %+v", last)
	}
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "waits its window")
	a.want("DELETE", alertsBase(a.o)+"/rules/"+vol.ID, a.o.owner, nil, 204)

	// Spike: at least 3x the previous window and at least 4 events.
	body := rule("Spike", a.ch, trig("spike", "count", 4, "minutes", 10, "factor", 3))
	body["projects"] = []string{"web"}
	a.createRule(a.o, body)
	a.exec(`UPDATE errors.events SET timestamp = now() - interval '15 minutes' WHERE project_id = $1`, a.webID) // 4 in the previous window
	for range 8 {
		a.ingest(a.key, ev("VolError", "v", nil))
	}
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "2x")
	for range 4 {
		a.ingest(a.key, ev("VolError", "v", nil))
	}
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "3x", "errors.spike")
	if last := a.ntf.last().n; last.Project == nil || last.Project.Slug != "web" || last.Data["previous"] != int64(4) {
		t.Fatalf("spike notification: %+v", last)
	}
	a.exec(`DELETE FROM errors.alert_rules WHERE org_id = $1`, a.o.id)

	// Reminder: unresolved for more than 2 hours with events in the last hour; then not again for 2 hours.
	a.createRule(a.o, rule("Reminder", a.ch, trig("reminder", "hours", 2)))
	a.ingest(a.key, ev("VolError", "v", nil))
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "young issue")
	a.exec(`UPDATE errors.issues SET first_seen = now() - interval '3 hours' WHERE project_id = $1`, a.webID)
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "old issue", "issue.reminder")
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "reminded already")
}

// The window of volume and spike runs per trigger: an alert about one issue does not hold them back.
func TestAlertCombinedTriggers(t *testing.T) {
	a := newAlertEnv(t)
	ctx := context.Background()
	r := a.createRule(a.o, rule("Combined", a.ch, trig("new_issue"), trig("volume", "count", 1, "minutes", 60), trig("spike", "count", 2, "minutes", 60, "factor", 2)))
	a.ingest(a.key, ev("ComboError", "v", nil))
	a.expect(t, "new", "issue.new_issue")
	a.ingest(a.key, ev("ComboError", "v", nil))
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "both", "errors.volume", "errors.spike")
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "each waits its window")

	// The rule cooldown still covers every trigger.
	a.exec(`UPDATE errors.alert_rules SET trigger_fired = '{}', rule_cooldown_minutes = 60 WHERE id = $1`, r.ID)
	_ = a.m.tickAlerts(ctx)
	a.expect(t, "rule cooldown")
}

func TestAlertDryRun(t *testing.T) {
	a := newAlertEnv(t)
	for range 3 {
		a.ingest(a.key, ev("DryError", "d", map[string]any{"environment": "production"}))
	}
	a.ingest(a.key, ev("OtherError", "o", map[string]any{"environment": "staging"}))
	var res struct{ Results []dryRunResult }
	body := map[string]any{"triggers": []any{trig("new_issue"), trig("frequency", "count", 2, "minutes", 60), trig("volume", "count", 1, "minutes", 60),
		trig("new_release"), trig("users", "count", 5, "minutes", 10), trig("spike", "count", 1, "minutes", 60, "factor", 2), trig("reminder", "hours", 1),
		trig("regression"), trig("escalating", "count", 1, "minutes", 10)},
		"filters": map[string]any{"environment": "production"}}
	_ = json.Unmarshal(a.want("POST", alertsBase(a.o)+"/dry-run", a.o.owner, body, 200), &res)
	got := map[string]int64{}
	for _, r := range res.Results {
		got[r.Type] = r.Fires
	}
	if got["new_issue"] != 1 || got["frequency"] != 1 || got["volume"] != 1 || got["users"] != 0 || got["spike"] != 1 || len(res.Results) != 9 {
		t.Fatalf("dry run: %+v", res.Results)
	}
	a.expect(t, "dry run sends nothing")
	a.want("POST", alertsBase(a.o)+"/dry-run", a.o.owner, map[string]any{"triggers": []any{}}, 422)
}

func TestAlertAPI(t *testing.T) {
	a := newAlertEnv(t)
	o, b := a.o, alertsBase(a.o)
	good := rule("Prod", a.ch, trig("new_issue"))

	// Permission matrix: errors.settings.manage (admin) or nothing (404).
	viewer, member, admin, stranger := a.member(o, kernel.RoleViewer), a.member(o, kernel.RoleMember), a.member(o, kernel.RoleAdmin), a.user()
	for _, u := range []string{viewer, member, stranger} {
		a.want("GET", b+"/rules", u, nil, 404)
		a.want("POST", b+"/rules", u, good, 404)
		a.want("POST", b+"/dry-run", u, good, 404)
	}
	a.want("GET", b+"/rules", "", nil, 401)
	var created struct{ Rule ruleJSON }
	_ = json.Unmarshal(a.want("POST", b+"/rules", admin, good, 201), &created)
	r := created.Rule
	if r.Name != "Prod" || len(r.Triggers) != 1 || r.IssueCooldownMinutes != 30 || r.CooldownMinutes != 0 || !strings.Contains(a.aud.json(), "errors.alert_rule.created") {
		t.Fatalf("created: %+v", r)
	}

	// A member granted errors.settings.manage for web only: may create web rules, never sees org-wide ones.
	webAdmin := a.member(o, kernel.RoleMember)
	a.exec(`INSERT INTO tenancy.grants (org_id, user_id, permission, project_id) VALUES ($1, $2, 'errors.settings.manage', $3)`, o.id, webAdmin, a.webID)
	var list struct{ Rules []ruleJSON }
	_ = json.Unmarshal(a.want("GET", b+"/rules", webAdmin, nil, 200), &list)
	if len(list.Rules) != 0 {
		t.Fatalf("project admin sees org-wide rules: %+v", list.Rules)
	}
	a.want("PUT", b+"/rules/"+r.ID, webAdmin, good, 404)
	var fieldErr struct{ Error kernel.APIError }
	_ = json.Unmarshal(a.want("POST", b+"/rules", webAdmin, good, 422), &fieldErr)
	if fieldErr.Error.Fields["projects"] == "" {
		t.Fatalf("org-wide rule by a project admin: %+v", fieldErr.Error.Fields)
	}
	webRule := rule("Web", a.ch, trig("new_issue"))
	webRule["projects"] = []string{"web"}
	a.want("POST", b+"/rules", webAdmin, webRule, 201)
	apiRule := rule("Api", a.ch, trig("new_issue"))
	apiRule["projects"] = []string{"api"}
	a.want("POST", b+"/rules", webAdmin, apiRule, 422)
	_ = json.Unmarshal(a.want("GET", b+"/rules", webAdmin, nil, 200), &list)
	if len(list.Rules) != 1 || list.Rules[0].Projects[0] != "web" {
		t.Fatalf("project admin rules: %+v", list.Rules)
	}
	_ = json.Unmarshal(a.want("GET", b+"/rules?project=api", admin, nil, 200), &list)
	if len(list.Rules) != 1 || list.Rules[0].ID != r.ID { // the org-wide rule covers api, the web rule does not
		t.Fatalf("project filter: %+v", list.Rules)
	}

	// Validation.
	fieldErr.Error.Fields = nil
	_ = json.Unmarshal(a.want("POST", b+"/rules", admin, map[string]any{"name": " "}, 422), &fieldErr)
	for _, f := range []string{"name", "triggers", "channels"} {
		if fieldErr.Error.Fields[f] == "" {
			t.Errorf("no field error for %s: %+v", f, fieldErr.Error.Fields)
		}
	}
	bad := map[string]any{"name": "x", "channels": []string{a.channel(a.org())}, "projects": []string{"nope"}, "cooldownMinutes": -1,
		"triggers": []any{trig("frequency", "count", 0, "minutes", 2000), trig("spike", "count", 1, "minutes", 10, "factor", 1), trig("bogus"),
			trig("reminder"), trig("new_issue"), trig("new_issue")},
		"filters":  map[string]any{"minLevel": "loud", "assigned": "maybe", "tags": []any{map[string]any{"key": ""}}},
		"assignTo": a.user()}
	fieldErr.Error.Fields = nil
	_ = json.Unmarshal(a.want("POST", b+"/rules", admin, bad, 422), &fieldErr)
	for _, f := range []string{"channels", "projects", "cooldownMinutes", "triggers.0.count", "triggers.0.minutes", "triggers.1.factor",
		"triggers.2.type", "triggers.3.hours", "triggers.5.type", "filters.minLevel", "filters.assigned", "filters.tags.0.key", "assignTo"} {
		if fieldErr.Error.Fields[f] == "" {
			t.Errorf("no field error for %s: %+v", f, fieldErr.Error.Fields)
		}
	}
	a.want("POST", b+"/rules", admin, map[string]any{"name": "x", "bogus": 1}, 400)

	// Tenant isolation: another org cannot reach the rule.
	other := a.org("web")
	ob := alertsBase(other)
	a.want("PUT", ob+"/rules/"+r.ID, other.owner, good, 404)
	a.want("DELETE", ob+"/rules/"+r.ID, other.owner, nil, 404)
	a.want("POST", ob+"/rules/"+r.ID+"/mute", other.owner, map[string]int{"minutes": 5}, 404)
	_ = json.Unmarshal(a.want("GET", ob+"/rules", other.owner, nil, 200), &list)
	if len(list.Rules) != 0 {
		t.Fatalf("other org sees %d rules", len(list.Rules))
	}
	a.want("PUT", b+"/rules/not-a-uuid", admin, good, 404)
	a.want("DELETE", b+"/rules/"+r.ID, admin, nil, 204)
	a.want("DELETE", b+"/rules/"+r.ID, admin, nil, 404)
	if !strings.Contains(a.aud.json(), "errors.alert_rule.deleted") {
		t.Error("delete not audited")
	}
}

// sealLegacy seals like the old alert rules did, to test their migration.
func sealLegacy(t *testing.T, plain string) string {
	master, _ := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	h := hmac.New(sha256.New, master)
	h.Write([]byte("pulseward/errors/webhook-url"))
	block, err := aes.NewCipher(h.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil))
}

func TestLegacyAlertMigration(t *testing.T) {
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	a := newAlertEnv(t)
	// Other tests' leftovers in the shared database are not this test's business.
	a.exec(`DELETE FROM errors.alert_rules WHERE org_id IS NULL OR targets <> '[]'`)
	targets, _ := json.Marshal([]map[string]string{
		{"id": "t1", "type": "generic", "host": "hooks.example.com", "url": sealLegacy(t, "https://hooks.example.com/x?token=s3cret")},
		{"id": "t2", "type": "slack", "host": "hooks.slack.com", "url": "garbage"},
	})
	var id string
	if err := a.pool.QueryRow(context.Background(), `INSERT INTO errors.alert_rules (project_id, project_ids, name, triggers, filters, targets)
		VALUES ($1, ARRAY[$1::uuid], 'Old rule', '[{"type":"new_issue"}]', '{"environment":"production","minLevel":""}', $2) RETURNING id::text`,
		a.webID, targets).Scan(&id); err != nil {
		t.Fatal(err)
	}
	a.m.migrateLegacyAlerts(context.Background())
	if len(a.ntf.imported) != 1 || a.ntf.imported[0] != a.o.id+" Old rule (hooks.example.com) generic https://hooks.example.com/x?token=s3cret" {
		t.Fatalf("imported: %v", a.ntf.imported)
	}
	var list struct{ Rules []ruleJSON }
	_ = json.Unmarshal(a.want("GET", alertsBase(a.o)+"/rules", a.o.owner, nil, 200), &list)
	if len(list.Rules) != 1 || list.Rules[0].ID != id || len(list.Rules[0].Channels) != 1 || list.Rules[0].LegacyTargets != 1 ||
		list.Rules[0].Projects[0] != "web" || list.Rules[0].Filters.Environment != "production" {
		t.Fatalf("migrated: %+v", list.Rules)
	}
	// Idempotent: the broken target stays, nothing is imported twice.
	a.m.migrateLegacyAlerts(context.Background())
	if len(a.ntf.imported) != 1 {
		t.Fatalf("imported again: %v", a.ntf.imported)
	}
	// The migrated rule fires through its new channel.
	a.ingest(a.key, ev("TypeError", "legacy", map[string]any{"environment": "production"}))
	a.expect(t, "migrated rule", "issue.new_issue")
	if a.ntf.last().channels[0] != list.Rules[0].Channels[0] {
		t.Fatal("wrong channel")
	}
}

func (e *apiEnv) count(sql string, a ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, a...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}
