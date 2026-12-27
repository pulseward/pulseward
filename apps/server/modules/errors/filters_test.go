// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestFilterEvent(t *testing.T) {
	all := compile(Filters{Localhost: true, BrowserExtensions: true, LegacyBrowsers: true, WebCrawlers: true,
		ErrorMessages: []string{"*ResizeObserver loop*", "NetworkError"}, Releases: []string{"*-preview"}})
	frame := func(path string) map[string]any {
		return map[string]any{"exception": map[string]any{"values": []any{map[string]any{"type": "Error", "value": "boom",
			"stacktrace": map[string]any{"frames": []any{map[string]any{"abs_path": "https://app.example/a.js", "function": "a"},
				map[string]any{"abs_path": path, "function": "b"}}}}}}}
	}
	ua := func(s string) map[string]any {
		return map[string]any{"message": "x", "request": map[string]any{"url": "https://app.example/", "headers": map[string]any{"User-Agent": s}}}
	}
	msg := func(typ, v string) map[string]any {
		return map[string]any{"exception": map[string]any{"values": []any{map[string]any{"type": typ, "value": v}}}}
	}
	for _, c := range []struct {
		name string
		raw  map[string]any
		ip   string
		want string
	}{
		{"app error", frame("https://app.example/b.js"), "", ""},
		{"extension frame raised", frame("chrome-extension://abc/content.js"), "", filterExtensions},
		{"extension only below", map[string]any{"exception": map[string]any{"values": []any{map[string]any{"type": "Error", "value": "x",
			"stacktrace": map[string]any{"frames": []any{map[string]any{"abs_path": "moz-extension://x/a.js"}, map[string]any{"abs_path": "https://app.example/a.js"}}}}}}}, "", ""},
		{"extension message", msg("TypeError", "Cannot read property of undefined (reading 'top.GLOBALS')"), "", filterExtensions},
		{"googlebot", ua("Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"), "", filterCrawlers},
		{"pingdom", ua("Pingdom.com_bot_version_1.4_(http://www.pingdom.com/)"), "", filterCrawlers},
		{"modern chrome", ua("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"), "", ""},
		{"ie11", ua("Mozilla/5.0 (Windows NT 10.0; Trident/7.0; rv:11.0) like Gecko"), "", filterLegacy},
		{"old safari", ua("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_12_6) AppleWebKit/603.3.8 (KHTML, like Gecko) Version/10.1.2 Safari/603.3.8"), "", filterLegacy},
		{"localhost url", map[string]any{"message": "x", "request": map[string]any{"url": "http://localhost:3000/p"}}, "", filterLocalhost},
		{"loopback ip", map[string]any{"message": "x", "user": map[string]any{"ip_address": "127.0.0.1"}}, "", filterLocalhost},
		{"message glob", msg("Error", "ResizeObserver loop limit exceeded"), "", filterMessages},
		{"message exact type", msg("NetworkError", ""), "", filterMessages},
		{"message no match", msg("Error", "NetworkError when attempting to fetch"), "", ""},
		{"release glob", map[string]any{"message": "x", "release": "web@1.2-PREVIEW"}, "", filterReleases},
	} {
		n := normalize(c.raw, newEventID(), time.Now())
		if got := filterEvent(all, &n, c.raw, c.ip, ""); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	// Disabled filters match nothing.
	none := compile(Filters{})
	n := normalize(frame("chrome-extension://abc/content.js"), newEventID(), time.Now())
	if got := filterEvent(none, &n, nil, "", ""); got != "" {
		t.Fatalf("all off: %q", got)
	}
}

func TestInboundFiltersAPI(t *testing.T) {
	a := newAlertEnv(t)
	path := "/api/v1/orgs/" + a.o.slug + "/projects/web/errors/filters"
	type resp struct {
		Filters Filters
		Stats   []filterStat
	}
	// A new project starts with the defaults: an extension error is answered 200 but not stored.
	if got := apiGet[resp](a.apiEnv, path, a.o.owner).Filters; !got.BrowserExtensions || !got.WebCrawlers || got.Localhost || got.LegacyBrowsers {
		t.Fatalf("defaults: %+v", got)
	}
	ext := map[string]any{"exception": map[string]any{"values": []any{map[string]any{"type": "Error", "value": "x",
		"stacktrace": map[string]any{"frames": []any{map[string]any{"abs_path": "chrome-extension://abc/c.js"}}}}}}}
	ext["event_id"] = newID()
	a.ingest(a.key, ext)
	a.ingest(a.key, ev("Kept", "x", map[string]any{"release": "1.0-preview"}))
	if got := a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`); got != 1 {
		t.Fatalf("stored %d events", got)
	}
	// Patterns: validated, saved, applied, audited.
	a.want("PUT", path, a.o.owner, map[string]any{"errorMessages": []string{"**"}}, 422)
	a.want("PUT", path, a.o.owner, map[string]any{"releases": []string{strings.Repeat("x", 201)}}, 422)
	many := make([]string, 51)
	for i := range many {
		many[i] = "p" + n(i)
	}
	a.want("PUT", path, a.o.owner, map[string]any{"errorMessages": many}, 422)
	var saved resp
	_ = json.Unmarshal(a.want("PUT", path, a.o.owner, map[string]any{"browserExtensions": true, "releases": []string{" *-preview ", "", "*-preview"},
		"errorMessages": []string{"Kept: *"}}, 200), &saved)
	if strings.Join(saved.Filters.Releases, ",") != "*-preview" {
		t.Fatalf("cleaned: %+v", saved.Filters)
	}
	if !strings.Contains(a.aud.json(), "errors.filters.updated") {
		t.Fatal("not audited")
	}
	a.ingest(a.key, ev("Other", "y", map[string]any{"release": "2.0-preview"}))
	a.ingest(a.key, ev("Kept", "x", nil))
	a.ingest(a.key, ev("Other", "y", nil))
	if got := a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`); got != 2 {
		t.Fatalf("stored %d events", got)
	}
	// Counts per filter and day.
	counts := map[string]int64{}
	for _, s := range apiGet[resp](a.apiEnv, path, a.o.owner).Stats {
		counts[s.Filter] += s.Count
	}
	if counts[filterExtensions] != 1 || counts[filterReleases] != 1 || counts[filterMessages] != 1 {
		t.Fatalf("counts %v", counts)
	}
	// Viewers cannot, other orgs see their own.
	viewer := a.member(a.o, "viewer")
	a.want("GET", path, viewer, nil, 404)
	other := a.org("web")
	if got := apiGet[resp](a.apiEnv, "/api/v1/orgs/"+other.slug+"/projects/web/errors/filters", other.owner); len(got.Stats) != 0 || len(got.Filters.Releases) != 0 {
		t.Fatalf("other org: %+v", got)
	}
}

func TestIssueHourlyCap(t *testing.T) {
	a := newAlertEnv(t)
	issueHourlyCap.Set(3)
	t.Cleanup(func() { issueHourlyCap.Set(issueHourlyCap.Default) })
	for i := 0; i < 5; i++ {
		a.ingest(a.key, ev("Loop", "x", map[string]any{"environment": "prod", "user": map[string]any{"id": "u" + n(i)}}))
	}
	num := a.number(t, "Loop")
	if got := a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`); got != 3 {
		t.Fatalf("stored %d", got)
	}
	_, _, iss := a.state(t, num)
	if iss.EventCount != 5 || iss.SampledEvents != 2 || iss.UserCount != 5 {
		t.Fatalf("issue: %+v", iss)
	}
	if got := a.raw(t, `SELECT x.event_count FROM errors.issue_environments x JOIN errors.issues i ON i.id = x.issue_id WHERE i.project_id = $1`); got != 5 {
		t.Fatalf("env count %d", got)
	}
	// A new hour starts a new window.
	a.exec(`UPDATE errors.issues SET hour_start = hour_start - interval '1 hour' WHERE project_id = $1`, a.webID)
	a.ingest(a.key, ev("Loop", "x", nil))
	if got := a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`); got != 4 {
		t.Fatalf("next hour stored %d", got)
	}
	// An event that reopens the issue is always stored.
	a.ingest(a.key, ev("Loop", "x", nil))
	a.ingest(a.key, ev("Loop", "x", nil))
	a.setStatus(t, num, map[string]any{"status": "resolved"}, 200)
	a.ingest(a.key, ev("Loop", "x", nil))
	if st, _, _ := a.state(t, num); st != "unresolved" || a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`) != 7 {
		t.Fatalf("regression not stored: %s", st)
	}
}

func TestPreviewEnvironmentRegression(t *testing.T) {
	a := newAlertEnv(t)
	at := func(env, rel string) map[string]any { return map[string]any{"environment": env, "release": rel} }
	a.ingest(a.key, ev("Prod", "x", at("production", "1.0")))
	num := a.number(t, "Prod")
	a.setStatus(t, num, map[string]any{"status": "resolved", "statusDetails": map[string]any{"inNextRelease": true}}, 200)
	time.Sleep(10 * time.Millisecond)
	// A preview deployment's new release in a new environment keeps it resolved...
	a.ingest(a.key, ev("Prod", "x", at("preview", "1.1-pr7")))
	a.ingest(a.key, ev("Prod", "x", at("preview", "1.1-pr7")))
	if st, _, _ := a.state(t, num); st != "resolved" {
		t.Fatalf("preview reopened: %s", st)
	}
	// ...the next release in production reopens it.
	a.ingest(a.key, ev("Prod", "x", at("production", "1.1")))
	if st, _, _ := a.state(t, num); st != "unresolved" {
		t.Fatalf("production did not reopen: %s", st)
	}
}

func TestRegressedSearchAfterUserDeletion(t *testing.T) {
	a := newAlertEnv(t)
	q := func() []int64 {
		return numbers(apiGet[issuePage](a.apiEnv, "/api/v1/orgs/"+a.o.slug+"/errors/issues?q="+url.QueryEscape("is:regressed"), a.o.owner).Issues)
	}
	patch := func(user, status string) {
		a.want("PATCH", a.o.base("web")+"/issues/"+n(a.number(t, "Gone")), user, map[string]any{"status": status}, 200)
	}
	a.ingest(a.key, ev("Gone", "x", nil))
	// Reopened by a member who is deleted afterwards: not a regression.
	admin := a.member(a.o, "admin")
	patch(a.o.owner, "resolved")
	patch(admin, "unresolved")
	a.exec(`DELETE FROM auth.users WHERE id = $1`, admin)
	if got := q(); len(got) != 0 {
		t.Fatalf("reopened by a deleted user counts as regressed: %v", got)
	}
	// Reopened by an event: regressed, until a user changes the status.
	patch(a.o.owner, "resolved")
	a.ingest(a.key, ev("Gone", "x", nil))
	if got := q(); len(got) != 1 {
		t.Fatalf("regression: %v", got)
	}
	patch(a.o.owner, "resolved")
	patch(a.o.owner, "unresolved")
	if got := q(); len(got) != 0 {
		t.Fatalf("reopened by a user: %v", got)
	}
}

func TestEnvelopeFeedbackBeforeEvent(t *testing.T) {
	a := newAlertEnv(t)
	event, _ := json.Marshal(ev("AfterFeedback", "x", nil))
	send := func(body string) (int, string) {
		req := httptest.NewRequest("POST", envelopePath, strings.NewReader(body))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+a.key)
		rec := httptest.NewRecorder()
		a.h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := send("{}\n" + `{"type":"feedback"}` + "\n" + `"broken"` + "\n" + `{"type":"event"}` + "\n" + string(event) + "\n")
	if code != 200 || !strings.Contains(body, `"id"`) || a.raw(t, `SELECT count(*) FROM errors.events WHERE project_id = $1`) != 1 {
		t.Fatalf("feedback before event: %d %s", code, body)
	}
	// A broken event item still fails.
	if code, _ := send("{}\n" + `{"type":"user_report"}` + "\n" + `"x"` + "\n" + `{"type":"event"}` + "\n" + `"not an object"` + "\n"); code != 400 {
		t.Fatalf("broken event: %d", code)
	}
}

func TestReleaseInfo(t *testing.T) {
	a := newAlertEnv(t)
	key := a.uploadKey(t)
	if code, _ := a.sentryAPI(t, "GET", "/releases/web@9/", key, nil); code != 404 {
		t.Fatalf("unknown: %d", code)
	}
	a.ingest(a.key, ev("Rel", "x", map[string]any{"release": "web@9"}))
	code, body := a.sentryAPI(t, "GET", "/releases/web@9/", key, nil)
	var info map[string]any
	_ = json.Unmarshal([]byte(body), &info)
	if code != 200 || info["version"] != "web@9" || info["newGroups"] != 1.0 || info["lastEvent"] == nil || info["dateCreated"] == nil {
		t.Fatalf("info: %d %s", code, body)
	}
	other := a.org("web")
	if code, _ := a.sentryAPI(t, "GET", "/releases/web@9/", a.ingestKey(other, "web"), nil); code != 401 && code != 403 && code != 404 {
		t.Fatalf("ingest key of another org: %d", code)
	}
}
