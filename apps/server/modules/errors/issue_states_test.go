// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// issueState reads issue `number` of the web project: status and the kinds of its activity, newest first.
func (a *alertEnv) state(t *testing.T, number int) (string, []string, Issue) {
	t.Helper()
	d := apiGet[IssueDetail](a.apiEnv, a.o.base("web")+"/issues/"+n(number), a.o.owner)
	var kinds []string
	for _, x := range d.Activity {
		kinds = append(kinds, x.Kind)
	}
	return d.Issue.Status, kinds, d.Issue
}

func (a *alertEnv) number(t *testing.T, typ string) int {
	t.Helper()
	var number int
	if err := a.pool.QueryRow(context.Background(), `SELECT number FROM errors.issues WHERE project_id = $1 AND type = $2`, a.webID, typ).Scan(&number); err != nil {
		t.Fatal(err)
	}
	return number
}

func (a *alertEnv) setStatus(t *testing.T, number int, body map[string]any, code int) {
	t.Helper()
	a.want("PATCH", a.o.base("web")+"/issues/"+n(number), a.o.owner, body, code)
}

// sentryAPI calls the Sentry release API with an upload key of the web project.
func (a *alertEnv) sentryAPI(t *testing.T, method, path, key string, body any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/0/organizations/"+a.o.slug+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (a *alertEnv) uploadKey(t *testing.T) string {
	t.Helper()
	var r struct{ Secret string }
	_ = json.Unmarshal(a.want("POST", "/api/v1/orgs/"+a.o.slug+"/projects/web/keys", a.o.owner,
		map[string]string{"name": "ci", "module": "errors", "kind": "upload"}, 201), &r)
	return r.Secret
}

func TestResolveInRelease(t *testing.T) {
	a := newAlertEnv(t)
	a.createRule(a.o, rule("Regressions", a.ch, trig("regression")))
	rel := func(v string) map[string]any { return map[string]any{"release": v} }
	// Without any release in the project, "next release" would never reopen: refused.
	a.ingest(a.key, ev("NoRelError", "x", nil))
	a.setStatus(t, a.number(t, "NoRelError"), map[string]any{"status": "resolved", "statusDetails": map[string]any{"inNextRelease": true}}, 422)
	a.ingest(a.key, ev("RelError", "x", rel("1.0")))
	num := a.number(t, "RelError")

	// In the next release: events of 1.0 and without a release keep it resolved, 2.0 reopens it.
	a.setStatus(t, num, map[string]any{"status": "resolved", "statusDetails": map[string]any{"inNextRelease": true}}, 200)
	if _, _, iss := a.state(t, num); !iss.StatusDetails.InNextRelease || iss.Status != "resolved" {
		t.Fatalf("resolved in next release: %+v", iss)
	}
	a.ingest(a.key, ev("RelError", "x", rel("1.0")))
	a.ingest(a.key, ev("RelError", "x", nil))
	if st, _, _ := a.state(t, num); st != "resolved" {
		t.Fatalf("old release reopened: %s", st)
	}
	a.expect(t, "no regression for the old release")
	a.ingest(a.key, ev("RelError", "x", rel("2.0")))
	st, kinds, iss := a.state(t, num)
	if st != "unresolved" || strings.Join(kinds, ",") != "regression,resolved" || iss.StatusDetails != (statusDetails{}) {
		t.Fatalf("after 2.0: %s %v %+v", st, kinds, iss.StatusDetails)
	}
	a.expect(t, "regression in 2.0", "issue.regression")

	// In the current release (latest = 2.0): 2.0 stays quiet; a release created by sentry-cli
	// afterwards counts as newer.
	a.setStatus(t, num, map[string]any{"status": "resolved", "statusDetails": map[string]any{"inRelease": "latest"}}, 200)
	if _, _, iss := a.state(t, num); iss.StatusDetails.InRelease != "2.0" {
		t.Fatalf("resolved in latest: %+v", iss.StatusDetails)
	}
	a.ingest(a.key, ev("RelError", "x", rel("2.0")))
	if st, _, _ := a.state(t, num); st != "resolved" {
		t.Fatalf("current release reopened: %s", st)
	}
	key := a.uploadKey(t)
	time.Sleep(10 * time.Millisecond) // first_seen of 3.0 after 2.0's
	if code, body := a.sentryAPI(t, "POST", "/releases/", key, map[string]any{"version": "3.0", "projects": []string{"web"}}); code != 201 {
		t.Fatalf("create release: %d %s", code, body)
	}
	a.ingest(a.key, ev("RelError", "x", rel("3.0")))
	if st, _, _ := a.state(t, num); st != "unresolved" {
		t.Fatalf("3.0 did not reopen: %s", st)
	}

	// Validation.
	a.setStatus(t, num, map[string]any{"status": "resolved", "statusDetails": map[string]any{"inRelease": "nope"}}, 422)
	a.setStatus(t, num, map[string]any{"status": "resolved", "statusDetails": map[string]any{"ignoreCount": 3}}, 422)
	a.setStatus(t, num, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreCount": 3, "ignoreUserCount": 1}}, 422)
	a.setStatus(t, num, map[string]any{"statusDetails": map[string]any{"inNextRelease": true}}, 422)
	if raw := a.want("PATCH", a.o.base("web")+"/issues", a.o.owner, map[string]any{"issues": []string{"WEB-" + n(num)}, "status": "resolved",
		"statusDetails": map[string]any{"inNextRelease": true}}, 200); !strings.Contains(string(raw), `"updated":1`) {
		t.Fatalf("bulk: %s", raw)
	}
	if st, _, iss := a.state(t, num); st != "resolved" || !iss.StatusDetails.InNextRelease {
		t.Fatalf("bulk resolve: %s %+v", st, iss.StatusDetails)
	}
}

func TestIgnoreConditions(t *testing.T) {
	a := newAlertEnv(t)
	a.createRule(a.o, rule("Regressions", a.ch, trig("regression")))
	ctx := context.Background()
	user := func(id string) map[string]any { return map[string]any{"user": map[string]any{"id": id}} }

	// Forever: stays ignored.
	a.ingest(a.key, ev("Forever", "x", nil))
	f := a.number(t, "Forever")
	a.setStatus(t, f, map[string]any{"status": "ignored"}, 200)
	a.ingest(a.key, ev("Forever", "x", nil))
	if st, kinds, _ := a.state(t, f); st != "ignored" || strings.Join(kinds, ",") != "ignored" {
		t.Fatalf("forever: %s %v", st, kinds)
	}

	// Until 2 more events: back on the second, alerting like a regression.
	a.ingest(a.key, ev("Count", "x", nil))
	c := a.number(t, "Count")
	a.setStatus(t, c, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreCount": 2}}, 200)
	if _, _, iss := a.state(t, c); iss.StatusDetails.IgnoreCount == nil || *iss.StatusDetails.IgnoreCount != 2 {
		t.Fatalf("ignoreCount left: %+v", iss.StatusDetails)
	}
	a.ingest(a.key, ev("Count", "x", nil))
	if st, _, iss := a.state(t, c); st != "ignored" || *iss.StatusDetails.IgnoreCount != 1 {
		t.Fatalf("after one event: %s %+v", st, iss.StatusDetails)
	}
	a.expect(t, "still ignored")
	a.ingest(a.key, ev("Count", "x", nil))
	if st, kinds, _ := a.state(t, c); st != "unresolved" || strings.Join(kinds, ",") != "unignored,ignored" {
		t.Fatalf("after two events: %s %v", st, kinds)
	}
	a.expect(t, "back from ignored", "issue.regression")

	// Until 1 more user: a repeat user does not count, a new one does.
	a.ingest(a.key, ev("Users", "x", user("u1")))
	u := a.number(t, "Users")
	a.setStatus(t, u, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreUserCount": 1}}, 200)
	a.ingest(a.key, ev("Users", "x", user("u1")))
	if st, _, _ := a.state(t, u); st != "ignored" {
		t.Fatalf("same user: %s", st)
	}
	a.ingest(a.key, ev("Users", "x", user("u2")))
	if st, _, _ := a.state(t, u); st != "unresolved" {
		t.Fatalf("new user: %s", st)
	}
	a.expect(t, "users", "issue.regression")

	// For a duration: the periodic sweep and an event after the time both unignore.
	a.ingest(a.key, ev("Snooze", "x", nil))
	s := a.number(t, "Snooze")
	a.setStatus(t, s, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreDuration": 30}}, 200)
	if _, _, iss := a.state(t, s); iss.StatusDetails.IgnoreUntil == nil || time.Until(*iss.StatusDetails.IgnoreUntil) < 29*time.Minute {
		t.Fatalf("ignoreUntil: %+v", iss.StatusDetails)
	}
	if got := a.raw(t, `SELECT count(*) FROM errors.issues WHERE project_id = $1 AND status = 'ignored'`); got != 2 {
		t.Fatalf("ignored issues %d", got)
	}
	a.exec(`UPDATE errors.issues SET ignore_until = now() - interval '1 minute' WHERE project_id = $1 AND number = $2`, a.webID, s)
	if _, err := a.m.unignoreExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if st, kinds, _ := a.state(t, s); st != "unresolved" || kinds[0] != "unignored" {
		t.Fatalf("sweep: %s %v", st, kinds)
	}
	a.setStatus(t, s, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreUntil": time.Now().Add(time.Hour)}}, 200)
	a.setStatus(t, s, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreUntil": time.Now().Add(-time.Hour)}}, 422)
	a.exec(`UPDATE errors.issues SET ignore_until = now() - interval '1 minute' WHERE project_id = $1 AND number = $2`, a.webID, s)
	a.ingest(a.key, ev("Snooze", "x", nil))
	if st, _, _ := a.state(t, s); st != "unresolved" {
		t.Fatalf("event after the time: %s", st)
	}
	a.expect(t, "snooze over", "issue.regression")

	// Until escalating: at least 10 events in an hour (no history); lowered here to 2.
	a.ingest(a.key, ev("Esc", "x", nil))
	e := a.number(t, "Esc")
	a.setStatus(t, e, map[string]any{"status": "ignored", "statusDetails": map[string]any{"ignoreUntilEscalating": true}}, 200)
	if got := a.raw(t, `SELECT ignore_rate FROM errors.issues WHERE project_id = $1 AND type = 'Esc'`); got != 10 {
		t.Fatalf("ignore_rate %d", got)
	}
	for _, q := range []string{"is:archived_until_escalating", "is:ignored", "is:archived"} {
		if got := numbers(apiGet[issuePage](a.apiEnv, a.o.base("web")+"/issues?q="+url.QueryEscape(q), a.o.owner).Issues); len(got) != 1 && q == "is:archived_until_escalating" {
			t.Fatalf("%s: %v", q, got)
		}
	}
	if got := numbers(apiGet[issuePage](a.apiEnv, a.o.base("web")+"/issues?q=is:archived_forever", a.o.owner).Issues); len(got) != 1 || got[0] != int64(f) {
		t.Fatalf("archived_forever: %v", got)
	}
	a.exec(`UPDATE errors.issues SET ignore_rate = 2 WHERE project_id = $1 AND number = $2`, a.webID, e)
	a.ingest(a.key, ev("Esc", "x", nil))
	if st, _, _ := a.state(t, e); st != "ignored" {
		t.Fatalf("one recent event: %s", st)
	}
	a.ingest(a.key, ev("Esc", "x", nil))
	if st, _, _ := a.state(t, e); st != "unresolved" {
		t.Fatalf("escalated: %s", st)
	}
	if got := numbers(apiGet[issuePage](a.apiEnv, a.o.base("web")+"/issues?q=is:regressed", a.o.owner).Issues); len(got) != 4 {
		t.Fatalf("is:regressed: %v", got)
	}
}

func (a *alertEnv) raw(t *testing.T, sql string) int64 {
	t.Helper()
	var v int64
	if err := a.pool.QueryRow(context.Background(), sql, a.webID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEnvelopeFeedbackAfterEvent(t *testing.T) {
	a := newAlertEnv(t)
	event, _ := json.Marshal(ev("Partial", "x", nil))
	body := "{}\n" + `{"type":"event"}` + "\n" + string(event) + "\n" + `{"type":"user_report"}` + "\n" + `"not an object"` + "\n"
	req := httptest.NewRequest("POST", envelopePath, strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+a.key)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"id"`) || a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`) != 1 {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	// A bad feedback item alone is dropped too (TestEnvelopeFeedbackBeforeEvent).
	req = httptest.NewRequest("POST", envelopePath, strings.NewReader("{}\n"+`{"type":"user_report"}`+"\n"+`"x"`+"\n"))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+a.key)
	rec = httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("bad item alone: %d", rec.Code)
	}
}

// Dropped item types get a rate limit for their categories; sessions and events do not.
func TestEnvelopeDroppedItemsRateLimit(t *testing.T) {
	a := newAlertEnv(t)
	send := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", envelopePath, strings.NewReader(body))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+a.key)
		rec := httptest.NewRecorder()
		a.h.ServeHTTP(rec, req)
		return rec
	}
	event, _ := json.Marshal(ev("Limited", "x", nil))
	rec := send("{}\n" + `{"type":"event"}` + "\n" + string(event) + "\n" + `{"type":"transaction"}` + "\n{}\n" +
		`{"type":"replay_event"}` + "\n{}\n" + `{"type":"replay_recording"}` + "\nx\n" + `{"type":"session"}` + "\n{}\n")
	if got := rec.Header().Get("X-Sentry-Rate-Limits"); rec.Code != 200 || got != "3600:transaction;replay:project" {
		t.Fatalf("got %d, X-Sentry-Rate-Limits %q", rec.Code, got)
	}
	if got := send("{}\n" + `{"type":"session"}` + "\n{}\n").Header().Get("X-Sentry-Rate-Limits"); got != "" {
		t.Errorf("sessions only: %q", got)
	}
}

func TestReleaseAPI(t *testing.T) {
	a := newAlertEnv(t)
	key := a.uploadKey(t)
	if code, body := a.sentryAPI(t, "POST", "/releases/", key, map[string]any{"version": "web@1.0", "projects": []string{"web"}, "extra": 1}); code != 201 ||
		!strings.Contains(body, `"newGroups":0`) || !strings.Contains(body, `"slug":"web"`) {
		t.Fatalf("new: %d %s", code, body)
	}
	if code, _ := a.sentryAPI(t, "POST", "/releases/", key, map[string]any{"version": "web@1.0"}); code != 200 {
		t.Fatalf("existing: %d", code)
	}
	for _, c := range []struct {
		body any
		code int
	}{{map[string]any{"version": "web@1.0", "projects": []string{"api"}}, 403}, {map[string]any{"version": "latest"}, 422}, {map[string]any{"version": "a/b"}, 422}} {
		if code, body := a.sentryAPI(t, "POST", "/releases/", key, c.body); code != c.code {
			t.Errorf("%v: %d %s, want %d", c.body, code, body, c.code)
		}
	}
	// finalize + set-commits --local (author emails are not stored).
	released := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	code, body := a.sentryAPI(t, "PUT", "/releases/web@1.0/", key, map[string]any{"projects": []string{"web"}, "dateReleased": released,
		"commits": []map[string]any{{"id": "abc123", "repository": "acme/web", "message": "Fix login", "author_name": "Ada", "author_email": "ada@example.com",
			"timestamp": "2026-11-19T10:00:00+01:00"}, {"id": "def456", "message": "Second"}}})
	if code != 200 || !strings.Contains(body, `"commitCount":2`) || !strings.Contains(body, `"dateReleased":"2026-11-20T12:00:00Z"`) {
		t.Fatalf("finalize: %d %s", code, body)
	}
	if code, _ := a.sentryAPI(t, "PUT", "/releases/nope/", key, map[string]any{"dateReleased": released}); code != 404 {
		t.Fatalf("unknown release: %d", code)
	}
	if n := a.raw(t, `SELECT count(*) FROM errors.release_commits WHERE project_id = $1 AND (message LIKE '%example.com%' OR author_name LIKE '%@%')`); n != 0 {
		t.Fatal("email stored")
	}
	// Deploys, also of a release only known from the deploy.
	if code, body := a.sentryAPI(t, "POST", "/releases/web@1.0/deploys/", key, map[string]any{"environment": "production", "name": "Deploy 1"}); code != 201 ||
		!strings.Contains(body, `"environment":"production"`) {
		t.Fatalf("deploy: %d %s", code, body)
	}
	if code, _ := a.sentryAPI(t, "POST", "/releases/web@1.0/deploys/", key, map[string]any{}); code != 422 {
		t.Fatalf("deploy without environment: %d", code)
	}
	if code, _ := a.sentryAPI(t, "POST", "/releases/web@2.0/deploys/", key, map[string]any{"environment": "staging"}); code != 201 {
		t.Fatalf("deploy of a new release: %d", code)
	}
	if code, body := a.sentryAPI(t, "GET", "/releases/web@1.0/deploys/", key, nil); code != 200 || !strings.Contains(body, `"name":"Deploy 1"`) {
		t.Fatalf("list deploys: %d %s", code, body)
	}
	if code, body := a.sentryAPI(t, "GET", "/repos/", key, nil); code != 200 || strings.TrimSpace(body) != "[]" {
		t.Fatalf("repos: %d %s", code, body)
	}
	// The release page shows them, without events.
	d := apiGet[ReleaseDetail](a.apiEnv, a.o.base("web")+"/releases/"+url.PathEscape("web@1.0"), a.o.owner)
	if len(d.Releases) != 1 || d.Releases[0].DateReleased == nil || len(d.Deploys) != 1 || d.Deploys[0].Project != "web" ||
		len(d.Commits) != 2 || d.Commits[0].ID != "abc123" || d.Commits[0].Author != "Ada" || d.Commits[0].Timestamp == nil {
		t.Fatalf("release detail: %+v", d)
	}
	// Another org's member sees nothing of it.
	other := a.org("web")
	a.want("GET", other.base("web")+"/releases/"+url.PathEscape("web@1.0"), other.owner, nil, 404)
}

func TestTraceSearch(t *testing.T) {
	a := newAlertEnv(t)
	trace := strings.Repeat("ab", 16)
	withTrace := map[string]any{"contexts": map[string]any{"trace": map[string]any{"trace_id": trace, "span_id": "0123456789abcdef"}}}
	a.ingest(a.key, ev("Traced", "x", withTrace))
	a.ingest(a.key, ev("Untraced", "x", nil))
	num := a.number(t, "Traced")
	a.setStatus(t, num, map[string]any{"status": "resolved"}, 200)
	list := func(q string) []int64 {
		return numbers(apiGet[issuePage](a.apiEnv, "/api/v1/orgs/"+a.o.slug+"/errors/issues?"+q, a.o.owner).Issues)
	}
	if got := list("q=trace:" + strings.ToUpper(trace)); len(got) != 1 || got[0] != int64(num) {
		t.Fatalf("trace (any status): %v", got)
	}
	if got := list("q=trace:" + trace + "&project=web"); len(got) != 1 {
		t.Fatalf("trace with project: %v", got)
	}
	if got := list("q=" + url.QueryEscape("trace:"+trace+" is:unresolved")); len(got) != 0 {
		t.Fatalf("trace is:unresolved: %v", got)
	}
	if got := list("q=trace:" + trace + "&status=unresolved"); len(got) != 0 {
		t.Fatalf("trace status=unresolved: %v", got)
	}
	a.want("GET", "/api/v1/orgs/"+a.o.slug+"/errors/issues?q=trace:xyz", a.o.owner, nil, 422)
	// Another org's member does not find it.
	other := a.org("web")
	if got := numbers(apiGet[issuePage](a.apiEnv, "/api/v1/orgs/"+other.slug+"/errors/issues?q=trace:"+trace, other.owner).Issues); len(got) != 0 {
		t.Fatalf("other org: %v", got)
	}
}
