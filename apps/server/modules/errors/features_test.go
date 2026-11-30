// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Repository links, suspect commits, external issue links, saved searches and Crons check-ins.

func TestRepoPath(t *testing.T) {
	repo := &Repository{StackRoot: "/srv/app/", SourceRoot: "backend"}
	for _, c := range []struct {
		repo       *Repository
		path, want string
	}{
		{nil, "app:///src/app.js", "src/app.js"},
		{nil, "webpack:///./src/a.ts", "src/a.ts"},
		{nil, "https://cdn.example.com/static/app.js?v=1", "static/app.js"},
		{nil, "C:\\code\\main.py", "C:/code/main.py"},
		{nil, "node_modules/react/index.js", ""},
		{nil, "<anonymous>", ""},
		{repo, "/srv/app/views.py", "backend/views.py"},
		{repo, "views.py", ""}, // outside the mapped root
	} {
		if got := repoPath(c.repo, c.path); got != c.want {
			t.Errorf("repoPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	gh := &Repository{URL: "https://github.com/acme/web", Provider: "github"}
	if got := fileURL(gh, "abc1234", true, "src/a b.js"); got != "https://github.com/acme/web/blob/abc1234/src/a%20b.js" {
		t.Errorf("github: %s", got)
	}
	gt := &Repository{URL: "https://codeberg.org/acme/web", Provider: "gitea"}
	if got := fileURL(gt, "main", false, "x.go"); got != "https://codeberg.org/acme/web/src/branch/main/x.go" {
		t.Errorf("gitea: %s", got)
	}
	if !touches("web/src/app.js", "src/app.js") || !touches("src/app.js", "web/src/app.js") || touches("src/app.js", "src/app.jsx") || touches("index.js", "lib/index.js") || !touches("index.js", "index.js") {
		t.Error("touches")
	}
}

func TestRepositoryAndSuspectCommits(t *testing.T) {
	a := newAlertEnv(t)
	repoPathURL := a.o.base("web") + "/repository"
	a.want("GET", repoPathURL, a.member(a.o, kernel.RoleMember), nil, 404) // errors.settings.manage only
	for _, bad := range []map[string]any{{"url": "http://github.com/acme/web"}, {"url": "https://github.com/acme"}, {"url": "https://x/a/b", "provider": "svn"},
		{"url": "https://github.com/acme/web", "defaultBranch": "a b"}, {"url": "https://u:p@github.com/acme/web"}, {"url": "javascript://github.com/acme/web"}} {
		a.want("PUT", repoPathURL, a.o.owner, bad, 422)
	}
	var saved struct{ Repository Repository }
	_ = json.Unmarshal(a.want("PUT", repoPathURL, a.o.owner, map[string]any{"url": "https://GitHub.com/acme/web.git/", "sourceRoot": "web"}, 200), &saved)
	if r := saved.Repository; r.URL != "https://github.com/acme/web" || r.Provider != "github" || r.DefaultBranch != "main" {
		t.Fatalf("saved: %+v", r)
	}
	if !strings.Contains(a.aud.json(), "errors.repository.updated") {
		t.Fatal("not audited")
	}
	other := a.org("web")
	a.want("GET", "/api/v1/orgs/"+a.o.slug+"/projects/web/errors/repository", other.owner, nil, 404)

	// set-commits --local with patch sets: the newest commit touched the stack's file.
	key := a.uploadKey(t)
	a.sentryAPI(t, "POST", "/releases/", key, map[string]any{"version": "web@1.0"})
	sha := strings.Repeat("ab", 20)
	if code, body := a.sentryAPI(t, "PUT", "/releases/web@1.0/", key, map[string]any{"commits": []map[string]any{
		{"id": sha, "message": "Break the app", "author_name": "Ada", "patch_set": []map[string]string{{"path": "web/src/app.js", "type": "M"}, {"path": "README.md", "type": "M"}}},
		{"id": "def4567", "message": "Docs", "patch_set": []map[string]string{{"path": "docs/x.md", "type": "A"}}},
	}}); code != 200 {
		t.Fatalf("set-commits: %d %s", code, body)
	}
	frames := map[string]any{"frames": []any{map[string]any{"filename": "app:///src/app.js", "function": "run", "in_app": true, "lineno": 7.0}}}
	a.ingest(a.key, map[string]any{"event_id": newID(), "release": "web@1.0",
		"exception": map[string]any{"values": []any{map[string]any{"type": "Suspect", "value": "x", "stacktrace": frames}}}})
	num := a.number(t, "Suspect")
	var d struct {
		SourceLinks    *SourceLinks
		SuspectCommits *SuspectCommits
	}
	_ = json.Unmarshal(a.want("GET", a.o.base("web")+"/issues/"+n(num)+"/events/latest", a.o.owner, nil, 200), &d)
	if d.SourceLinks == nil || d.SourceLinks.Ref != sha || d.SourceLinks.Files["app:///src/app.js"] != "https://github.com/acme/web/blob/"+sha+"/web/src/app.js" {
		t.Fatalf("source links: %+v", d.SourceLinks)
	}
	s := d.SuspectCommits
	if s == nil || !s.Suspect || s.Total != 2 || len(s.Commits) != 1 || s.Commits[0].ID != sha || strings.Join(s.Commits[0].Files, ",") != "web/src/app.js" {
		t.Fatalf("suspects: %+v", s)
	}

	// Without a touching commit: the release's commits, not suspect; without a repository: no links.
	a.want("DELETE", repoPathURL, a.o.owner, nil, 204)
	a.ingest(a.key, map[string]any{"event_id": newID(), "release": "web@1.0",
		"exception": map[string]any{"values": []any{map[string]any{"type": "Elsewhere", "value": "x", "stacktrace": map[string]any{"frames": []any{
			map[string]any{"filename": "lib/other.js", "in_app": true}}}}}}})
	_ = json.Unmarshal(a.want("GET", a.o.base("web")+"/issues/"+n(a.number(t, "Elsewhere"))+"/events/latest", a.o.owner, nil, 200), &d)
	if d.SourceLinks != nil || d.SuspectCommits == nil || d.SuspectCommits.Suspect || len(d.SuspectCommits.Commits) != 2 {
		t.Fatalf("fallback: %+v %+v", d.SourceLinks, d.SuspectCommits)
	}
}

func TestIssueLinks(t *testing.T) {
	a := newAlertEnv(t)
	a.ingest(a.key, ev("Linked", "x", nil))
	path := a.o.base("web") + "/issues/" + n(a.number(t, "Linked"))
	a.want("POST", path+"/links", a.o.owner, map[string]string{"url": "javascript:alert(1)"}, 422)
	a.want("POST", path+"/links", a.o.owner, map[string]string{"url": "https://x.example/1", "title": "a\nb"}, 422)
	a.want("POST", path+"/links", a.member(a.o, kernel.RoleViewer), map[string]string{"url": "https://x.example/1"}, 404)
	var r struct{ Link IssueLink }
	_ = json.Unmarshal(a.want("POST", path+"/links", a.member(a.o, kernel.RoleMember), map[string]string{"url": "https://linear.app/acme/issue/ENG-42", "title": "ENG-42"}, 201), &r)
	d := apiGet[IssueDetail](a.apiEnv, path, a.o.owner)
	if len(d.Issue.Links) != 1 || d.Issue.Links[0].Title != "ENG-42" || d.Activity[0].Kind != "link_added" {
		t.Fatalf("detail: %+v %+v", d.Issue.Links, d.Activity)
	}
	if list := apiGet[issuePage](a.apiEnv, "/api/v1/orgs/"+a.o.slug+"/errors/issues", a.o.owner); len(list.Issues[0].Links) != 1 {
		t.Fatalf("list: %+v", list.Issues)
	}
	other := a.org("web")
	a.want("DELETE", "/api/v1/orgs/"+other.slug+"/errors/issues/WEB-1/links/"+r.Link.ID, other.owner, nil, 404)
	a.want("DELETE", path+"/links/"+r.Link.ID, a.o.owner, nil, 204)
	a.want("DELETE", path+"/links/"+r.Link.ID, a.o.owner, nil, 404)
	if d := apiGet[IssueDetail](a.apiEnv, path, a.o.owner); len(d.Issue.Links) != 0 || d.Activity[0].Kind != "link_removed" {
		t.Fatalf("after delete: %+v", d.Activity)
	}
	if strings.Contains(a.aud.json(), "link") {
		t.Fatal("triage was audited")
	}
}

func TestSavedSearches(t *testing.T) {
	a := newAlertEnv(t)
	base := "/api/v1/orgs/" + a.o.slug + "/errors/searches"
	member, viewer := a.member(a.o, kernel.RoleMember), a.member(a.o, kernel.RoleViewer)
	a.want("POST", base, viewer, map[string]string{"name": "x", "query": "q=a"}, 404)
	a.want("POST", base, member, map[string]string{"name": " ", "query": "q=a"}, 422)
	var all, web struct{ Search SavedSearch }
	_ = json.Unmarshal(a.want("POST", base, member, map[string]string{"name": "Everything", "query": "?status=all"}, 201), &all)
	_ = json.Unmarshal(a.want("POST", base+"?project=web", member, map[string]string{"name": "Web only", "query": "project=web&q=is%3Aregressed"}, 201), &web)
	if all.Search.Query != "status=all" || !all.Search.Mine {
		t.Fatalf("created: %+v", all.Search)
	}
	type list struct{ Searches []SavedSearch }
	names := func(l list) (out []string) {
		for _, s := range l.Searches {
			out = append(out, s.Name)
		}
		return
	}
	if got := names(apiGet[list](a.apiEnv, base, viewer)); strings.Join(got, ",") != "Everything,Web only" {
		t.Fatalf("viewer list: %v", got)
	}
	// Narrowed to web, a search covering web and api is not listed: it is listed only to those who see all its projects.
	if got := names(apiGet[list](a.apiEnv, base+"?project=web", viewer)); strings.Join(got, ",") != "Web only" {
		t.Fatalf("web list: %v", got)
	}
	a.want("PATCH", base+"/"+all.Search.ID, viewer, map[string]string{"name": "x"}, 404)
	a.want("PATCH", base+"/"+all.Search.ID, a.o.owner, map[string]string{"name": "All issues"}, 200)
	other := a.org("web")
	if got := names(apiGet[list](a.apiEnv, "/api/v1/orgs/"+other.slug+"/errors/searches", other.owner)); len(got) != 0 {
		t.Fatalf("other org: %v", got)
	}
	a.want("DELETE", "/api/v1/orgs/"+other.slug+"/errors/searches/"+web.Search.ID, other.owner, nil, 404)
	a.want("DELETE", base+"/"+web.Search.ID, member, nil, 204)
	j := a.aud.json()
	for _, act := range []string{"errors.search.created", "errors.search.renamed", "errors.search.deleted"} {
		if !strings.Contains(j, act) {
			t.Errorf("%s not audited", act)
		}
	}
}

// fakeHeartbeats records check-ins.
type fakeHeartbeats struct {
	mu  sync.Mutex
	got []kernel.CheckIn
	pid []string
}

func (f *fakeHeartbeats) CheckIn(_ context.Context, _ kernel.Org, p kernel.Project, in kernel.CheckIn) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got, f.pid = append(f.got, in), append(f.pid, p.ID)
	return true, nil
}

func TestParseCheckIn(t *testing.T) {
	in, err := parseCheckIn([]byte(`{"monitor_slug":"nightly","status":"ok","duration":1.5,
		"monitor_config":{"schedule":{"type":"interval","value":2,"unit":"hour"},"checkin_margin":5}}`))
	if err != nil || in.Slug != "nightly" || *in.DurationMs != 1500 || in.Schedule == nil || in.Schedule.IntervalS != 7200 || in.Schedule.MarginMinutes != 5 {
		t.Fatalf("interval: %+v %v", in, err)
	}
	in, _ = parseCheckIn([]byte(`{"monitor_slug":"c","status":"in_progress","monitor_config":{"schedule":{"type":"crontab","value":"0 3 * * *"},"timezone":"Europe/Vienna"}}`))
	if in.Schedule == nil || in.Schedule.Crontab != "0 3 * * *" || in.Schedule.Timezone != "Europe/Vienna" {
		t.Fatalf("crontab: %+v", in.Schedule)
	}
	in, _ = parseCheckIn([]byte(`{"monitor_slug":"c","status":"error","monitor_config":{"schedule":{"type":"interval","value":1,"unit":"fortnight"}}}`))
	if in.Schedule != nil {
		t.Fatal("unknown unit kept")
	}
	for _, bad := range []string{`{"status":"ok"}`, `{"monitor_slug":"x","status":"timeout"}`, `[]`} {
		if _, err := parseCheckIn([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestEnvelopeCheckIn(t *testing.T) {
	a := newAlertEnv(t)
	hb := &fakeHeartbeats{}
	a.m.SetHeartbeats(hb)
	req := httptest.NewRequest("POST", envelopePath, strings.NewReader("{}\n"+`{"type":"check_in"}`+"\n"+
		`{"check_in_id":"83a7c03ed0a04e1b97e2e3b18d38f244","monitor_slug":"nightly-backup","status":"in_progress"}`+"\n"))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+a.key)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("X-Sentry-Rate-Limits") != "" {
		t.Fatalf("got %d, rate limits %q", rec.Code, rec.Header().Get("X-Sentry-Rate-Limits"))
	}
	if len(hb.got) != 1 || hb.got[0].Slug != "nightly-backup" || hb.got[0].Status != "in_progress" || hb.pid[0] != a.webID {
		t.Fatalf("check-ins: %+v %v", hb.got, hb.pid)
	}

	// monitor_config reaches Uptime (which then may create the monitor) only once the project opted in.
	send := func() *kernel.CronJob {
		t.Helper()
		req := httptest.NewRequest("POST", envelopePath, strings.NewReader("{}\n"+`{"type":"check_in"}`+"\n"+
			`{"monitor_slug":"db-dump","status":"ok","monitor_config":{"schedule":{"type":"crontab","value":"0 3 * * *"}}}`+"\n"))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+a.key)
		a.h.ServeHTTP(httptest.NewRecorder(), req)
		return hb.got[len(hb.got)-1].Schedule
	}
	path := a.o.base("web") + "/crons"
	if s := send(); s != nil {
		t.Fatalf("default off, schedule passed on: %+v", s)
	}
	if !strings.Contains(string(a.want("GET", path, a.o.owner, nil, 200)), `"createMonitors":false`) {
		t.Fatal("default not off")
	}
	a.want("PUT", path, a.o.owner, map[string]any{}, 422)
	a.want("PUT", path, a.o.owner, map[string]any{"createMonitors": true}, 200)
	if !strings.Contains(a.aud.json(), "errors.crons.updated") {
		t.Fatal("not audited")
	}
	if s := send(); s == nil || s.Crontab != "0 3 * * *" {
		t.Fatalf("on, schedule dropped: %+v", s)
	}
	// Viewers cannot; another org's project of the same slug keeps its own (off) setting.
	a.want("PUT", path, a.member(a.o, "viewer"), map[string]any{"createMonitors": false}, 404)
	other := a.org("web")
	if !strings.Contains(string(a.want("GET", "/api/v1/orgs/"+other.slug+"/projects/web/errors/crons", other.owner, nil, 200)), `"createMonitors":false`) {
		t.Fatal("other org sees this setting")
	}
	a.want("GET", path, other.owner, nil, 404)
}
