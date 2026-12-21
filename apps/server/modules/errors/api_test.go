// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Test helpers are prefixed with api so they cannot collide with the ingestion tests in this package.

// apiAuth signs requests in as the user in X-Test-User.
type apiAuth struct{}

func (apiAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
}

type apiAudit struct {
	mu     sync.Mutex
	events []kernel.AuditEvent
}

func (a *apiAudit) Record(_ context.Context, e kernel.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

type apiEnv struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
	ten  *tenancy.Module
	aud  *apiAudit
	ntf  *fakeNotifier
	m    *Module
}

func newAPIEnv(t *testing.T) *apiEnv {
	t.Helper()
	dsn := dbtest.URL(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	aud := &apiAudit{}
	ntf := &fakeNotifier{valid: map[string]string{}}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: aud, Notify: ntf}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(apiAuth{}, ten, ten)
	em := New(deps)
	em.SetCore(au, ten)
	em.SetProjects(ten)
	if err := p.Add(au, ten, em); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &apiEnv{t: t, h: mux, pool: pool, ten: ten, aud: aud, ntf: ntf, m: em}
}

func apiUniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *apiEnv) exec(sql string, a ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, a...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *apiEnv) user() string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, 'Test') RETURNING id::text`,
		apiUniq()+"@example.com").Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// do sends a request as user and returns the status and body.
func (e *apiEnv) do(method, path, user string, body any) (int, []byte) {
	e.t.Helper()
	var rd bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = *bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, orgWide(path), &rd)
	req.Header.Set("X-Requested-With", "pulseward")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (e *apiEnv) want(method, path, user string, body any, code int) []byte {
	e.t.Helper()
	got, b := e.do(method, path, user, body)
	if got != code {
		e.t.Fatalf("%s %s: got %d %s, want %d", method, path, got, b, code)
	}
	return b
}

// apiGet GETs path as user, expects 200 and decodes the body into T.
func apiGet[T any](e *apiEnv, path, user string) T {
	e.t.Helper()
	var v T
	if err := json.Unmarshal(e.want("GET", path, user, nil, 200), &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

type apiOrg struct {
	slug, id, owner string
	projects        map[string]string // slug -> ID
}

// base is the errors API prefix of one of the org's projects. Paths under it name the org-wide
// routes as seen with that project selected: e.do maps them with orgWide.
func (o apiOrg) base(project string) string {
	return "/api/v1/orgs/" + o.slug + "/projects/" + project + "/errors"
}

var projectPathRe = regexp.MustCompile(`^/api/v1/orgs/([^/]+)/projects/([^/]+)/errors(/[^?]*)?(\?.*)?$`)
var issuePathRe = regexp.MustCompile(`^/issues/([0-9]+)(/.*)?$`)

// orgWide maps a project-style dashboard path (o.base) onto the OrgWide route it now is:
// /issues/<n>/... becomes /issues/<PROJECT>-<n>/..., other paths get ?project=<project>. Project
// routes (source maps) and anything else pass unchanged.
func orgWide(path string) string {
	m := projectPathRe.FindStringSubmatch(path)
	if m == nil || strings.HasPrefix(m[3], "/sourcemaps") || strings.HasPrefix(m[3], "/filters") || strings.HasPrefix(m[3], "/redaction") || strings.HasPrefix(m[3], "/auto-resolve") || strings.HasPrefix(m[3], "/grouping") || strings.HasPrefix(m[3], "/repository") || strings.HasPrefix(m[3], "/crons") {
		return path
	}
	org, project, rest, query := m[1], m[2], m[3], strings.TrimPrefix(m[4], "?")
	if im := issuePathRe.FindStringSubmatch(rest); im != nil {
		rest = "/issues/" + strings.ToUpper(project) + "-" + im[1] + im[2]
	} else {
		query = strings.TrimPrefix(query+"&project="+project, "&")
	}
	if query != "" {
		query = "?" + query
	}
	return "/api/v1/orgs/" + org + "/errors" + rest + query
}

// org creates an org owned by a new user with the given projects.
func (e *apiEnv) org(projects ...string) apiOrg {
	e.t.Helper()
	o := apiOrg{slug: "t-" + apiUniq(), owner: e.user(), projects: map[string]string{}}
	var r struct{ Org struct{ ID string } }
	_ = json.Unmarshal(e.want("POST", "/api/v1/orgs", o.owner, map[string]string{"name": "Org", "slug": o.slug}, 201), &r)
	o.id = r.Org.ID
	ko, err := e.ten.Org(context.Background(), o.slug)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, p := range projects {
		e.want("POST", "/api/v1/orgs/"+o.slug+"/projects", o.owner, map[string]string{"name": p, "slug": p}, 201)
		kp, err := e.ten.Project(context.Background(), ko, p)
		if err != nil {
			e.t.Fatal(err)
		}
		o.projects[p] = kp.ID
	}
	return o
}

func (e *apiEnv) member(o apiOrg, role kernel.Role) string {
	e.t.Helper()
	id := e.user()
	e.exec(`INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, $3)`, o.id, id, role)
	return id
}

type apiIssue struct {
	title, culprit, level, status string
}

// issue inserts an issue without events (seen times are set by its first event) and returns its ID.
func (e *apiEnv) issue(projectID string, number int64, is apiIssue) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO errors.issues
		(project_id, number, fingerprint, title, culprit, type, level, platform, status, first_seen, last_seen)
		VALUES ($1, $2, sha256(random()::text::bytea), $3, $4, 'TypeError', $5, 'javascript', $6, now(), now()) RETURNING id::text`,
		projectID, number, is.title, is.culprit, is.level, is.status).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// event stores an event of issueID the way ingestion does (event row, issue, environment and
// release aggregates) and returns its 32-hex event ID. mod may adjust the event.
func (e *apiEnv) event(issueID string, ts time.Time, env, release string, mod func(*Event)) string {
	e.t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	ev := Event{
		EventID: hex.EncodeToString(b), Timestamp: ts, ReceivedAt: ts, Level: "error", Platform: "javascript",
		Environment: env, Release: release,
		Exceptions: []Exception{
			{Type: "Error", Value: "the cause"},
			{Type: "TypeError", Value: "x is undefined", Mechanism: &Mechanism{Type: "onerror"},
				Stacktrace: &Stacktrace{Frames: []Frame{{Filename: "app.js", Function: "main", Lineno: 3, InApp: true}}}},
		},
		User: map[string]any{"id": "u-1", "email": "a@example.com"},
		Tags: [][2]string{{"browser", "Chrome"}, {"os", "Linux"}},
	}
	if mod != nil {
		mod(&ev)
	}
	data, _ := json.Marshal(ev)
	e.exec(`WITH ev AS (
			INSERT INTO errors.events (project_id, issue_id, event_id, timestamp, environment, release, level, data)
			SELECT project_id, id, $2::uuid, $3, $4, $5, $6, $7 FROM errors.issues WHERE id = $1 RETURNING project_id),
		iss AS (
			UPDATE errors.issues SET
				first_seen = CASE WHEN event_count = 0 THEN $3 ELSE LEAST(first_seen, $3) END,
				last_seen = CASE WHEN event_count = 0 THEN $3 ELSE GREATEST(last_seen, $3) END,
				first_release = CASE WHEN event_count = 0 THEN $5 ELSE first_release END,
				last_release = $5, event_count = event_count + 1
			WHERE id = $1),
		ie AS (
			INSERT INTO errors.issue_environments AS x (issue_id, environment, first_seen, last_seen, event_count)
			VALUES ($1, $4, $3, $3, 1) ON CONFLICT (issue_id, environment) DO UPDATE SET
				first_seen = LEAST(x.first_seen, $3), last_seen = GREATEST(x.last_seen, $3), event_count = x.event_count + 1)
		INSERT INTO errors.releases AS r (project_id, version, first_seen, last_seen, event_count)
		SELECT project_id, $5, $3, $3, 1 FROM ev WHERE $5 <> ''
		ON CONFLICT (project_id, version) DO UPDATE SET
			first_seen = LEAST(r.first_seen, $3), last_seen = GREATEST(r.last_seen, $3), event_count = r.event_count + 1`,
		issueID, ev.EventID, ts, env, release, ev.Level, data)
	return ev.EventID
}

type issuePage struct {
	Issues     []Issue
	NextCursor *string
}

type eventPage struct {
	Events     []ProjectEvent
	NextCursor *string
}

type eventDetail struct {
	Event       Event
	PrevEventID *string
	NextEventID *string
	Position    int64
	EventCount  int64
}

func numbers(list []Issue) []int64 {
	out := []int64{}
	for _, i := range list {
		out = append(out, i.Number)
	}
	return out
}

func TestAPIPermissions(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	viewer, member, admin, outsider := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember), e.member(o, kernel.RoleAdmin), e.user()
	id := e.issue(o.projects["web"], 1, apiIssue{"TypeError: x", "main", "error", "unresolved"})
	e.event(id, time.Now(), "production", "1.0.0", nil)
	b := o.base("web")

	for _, path := range []string{"/overview", "/issues", "/issues/1", "/issues/1/events", "/issues/1/events/latest", "/events", "/releases"} {
		e.want("GET", b+path, viewer, nil, 200)
		e.want("GET", b+path, outsider, nil, 404)
	}
	e.want("GET", b+"/issues", "", nil, 401)

	resolve := map[string]string{"status": "resolved"}
	e.want("PATCH", b+"/issues/1", viewer, resolve, 404)
	e.want("PATCH", b+"/issues/1", outsider, resolve, 404)
	var r struct{ Issue Issue }
	_ = json.Unmarshal(e.want("PATCH", b+"/issues/1", member, resolve, 200), &r)
	if r.Issue.Status != "resolved" {
		t.Fatalf("status %q", r.Issue.Status)
	}

	e.want("DELETE", b+"/issues/1", viewer, nil, 404)
	e.want("DELETE", b+"/issues/1", member, nil, 404)
	e.want("DELETE", b+"/issues/1", admin, nil, 204)
	e.want("GET", b+"/issues/1", admin, nil, 404)
	e.want("DELETE", b+"/issues/1", admin, nil, 404)
	var events int
	_ = e.pool.QueryRow(context.Background(), `SELECT count(*) FROM errors.events WHERE issue_id = $1`, id).Scan(&events)
	if events != 0 {
		t.Fatalf("%d events left after delete", events)
	}
	a := e.aud.events[len(e.aud.events)-1]
	if a.Action != "errors.issue.deleted" || a.TargetID != id || a.ProjectID != o.projects["web"] || a.OrgID != o.id ||
		a.Meta["number"] != int64(1) || a.Meta["title"] != "TypeError: x" {
		t.Fatalf("audit %+v", a)
	}
}

func TestAPIPatch(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	id := e.issue(o.projects["web"], 1, apiIssue{"T", "c", "error", "unresolved"})
	e.event(id, time.Now(), "", "", nil)
	b := o.base("web")
	changed := func() (at *time.Time, by *string) {
		_ = e.pool.QueryRow(context.Background(), `SELECT status_changed_at, status_changed_by::text FROM errors.issues WHERE id = $1`, id).Scan(&at, &by)
		return at, by
	}
	for _, body := range []any{map[string]string{"status": "open"}, map[string]string{"status": ""}} {
		e.want("PATCH", b+"/issues/1", o.owner, body, 422)
	}
	e.want("PATCH", b+"/issues/1", o.owner, map[string]string{"status": "ignored", "x": "y"}, 400)
	e.want("PATCH", b+"/issues/abc", o.owner, map[string]string{"status": "ignored"}, 404)
	e.want("PATCH", b+"/issues/99", o.owner, map[string]string{"status": "ignored"}, 404)

	e.want("PATCH", b+"/issues/1", o.owner, map[string]string{"status": "unresolved"}, 200) // no-op
	if at, _ := changed(); at != nil {
		t.Fatal("same status changed status_changed_at")
	}
	e.want("PATCH", b+"/issues/1", o.owner, map[string]string{"status": "ignored"}, 200)
	at1, by := changed()
	if at1 == nil || by == nil || *by != o.owner {
		t.Fatalf("changed at %v by %v", at1, by)
	}
	e.want("PATCH", b+"/issues/1", o.owner, map[string]string{"status": "ignored"}, 200)
	if at2, _ := changed(); !at2.Equal(*at1) {
		t.Fatal("same status changed status_changed_at")
	}
	for _, a := range e.aud.events {
		if strings.HasPrefix(a.Action, "errors.") {
			t.Fatalf("triage was audited: %+v", a)
		}
	}
}

func TestAPIIsolation(t *testing.T) {
	e := newAPIEnv(t)
	a, other := e.org("web", "api"), e.org("web")
	now := time.Now()
	ev := map[string]string{}
	for name, pid := range map[string]string{"a-web": a.projects["web"], "a-api": a.projects["api"], "b-web": other.projects["web"]} {
		id := e.issue(pid, 1, apiIssue{"title " + name, "c", "error", "unresolved"})
		ev[name] = e.event(id, now, "production", "rel-"+name, nil)
	}
	for _, c := range []struct{ base, name string }{{a.base("web"), "a-web"}, {a.base("api"), "a-api"}} {
		if got := apiGet[IssueDetail](e, c.base+"/issues/1", a.owner).Issue.Title; got != "title "+c.name {
			t.Fatalf("%s: got %q", c.name, got)
		}
		if l := apiGet[issuePage](e, c.base+"/issues", a.owner).Issues; len(l) != 1 || l[0].Title != "title "+c.name {
			t.Fatalf("%s list: %+v", c.name, l)
		}
		if l := apiGet[eventPage](e, c.base+"/events", a.owner).Events; len(l) != 1 || l[0].EventID != ev[c.name] {
			t.Fatalf("%s events: %+v", c.name, l)
		}
		if l := apiGet[struct{ Releases []Release }](e, c.base+"/releases", a.owner).Releases; len(l) != 1 || l[0].Version != "rel-"+c.name {
			t.Fatalf("%s releases: %+v", c.name, l)
		}
	}
	// Another project's event through this project's issue 1.
	e.want("GET", a.base("web")+"/issues/1/events/"+ev["a-api"], a.owner, nil, 404)
	// Another org: the owner of a is not a member of other.
	e.want("GET", other.base("web")+"/issues/1", a.owner, nil, 404)
	e.want("GET", other.base("web")+"/issues/1/events/"+ev["b-web"], a.owner, nil, 404)
	e.want("PATCH", other.base("web")+"/issues/1", a.owner, map[string]string{"status": "resolved"}, 404)
	e.want("DELETE", other.base("web")+"/issues/1", a.owner, nil, 404)
	if s := apiGet[IssueDetail](e, other.base("web")+"/issues/1", other.owner).Issue.Status; s != "unresolved" {
		t.Fatalf("other org's issue changed: %s", s)
	}
}

func TestAPIIssueList(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	pid, b, u := o.projects["web"], o.base("web"), o.owner
	now := time.Now().Truncate(time.Second)
	// number: title, culprit, level, status; events (env, age)
	type ev struct {
		env string
		age time.Duration
	}
	seed := []struct {
		is     apiIssue
		events []ev
	}{
		{apiIssue{"TypeError: x is undefined", "app.js in main", "error", "unresolved"}, []ev{{"production", 5 * time.Hour}, {"production", 4 * time.Hour}, {"staging", time.Minute}}},
		{apiIssue{"100% CPU", "worker", "warning", "unresolved"}, []ev{{"production", 2 * time.Hour}}},
		{apiIssue{"Disk full", "my_module.save", "fatal", "resolved"}, []ev{{"staging", 3 * time.Hour}, {"staging", 3 * time.Hour}, {"staging", 3 * time.Hour}, {"staging", 3 * time.Hour}}},
		{apiIssue{"Timeout", `C:\path\x`, "error", "ignored"}, []ev{{"production", 10 * time.Hour}}},
		{apiIssue{"typeerror lower", "other", "info", "unresolved"}, []ev{{"production", time.Hour}}},
	}
	for i, s := range seed {
		id := e.issue(pid, int64(i+1), s.is)
		for _, x := range s.events {
			e.event(id, now.Add(-x.age), x.env, "", nil)
		}
	}
	list := func(query string) []int64 {
		t.Helper()
		return numbers(apiGet[issuePage](e, b+"/issues?"+query, u).Issues)
	}
	cases := []struct {
		query string
		want  []int64
	}{
		{"", []int64{1, 5, 2}},                 // unresolved by lastSeen
		{"status=all", []int64{1, 5, 2, 3, 4}}, // lastSeen
		{"status=resolved", []int64{3}},        //
		{"status=ignored", []int64{4}},         //
		{"status=all&sort=firstSeen", []int64{5, 2, 3, 1, 4}},
		{"status=all&sort=events", []int64{3, 1, 5, 4, 2}}, // ties on count: id DESC
		{"status=all&sort=events&order=asc", []int64{2, 4, 5, 1, 3}},
		{"status=all&order=asc", []int64{4, 3, 2, 5, 1}},
		{"status=all&level=error", []int64{1, 4}},
		{"status=all&level=debug", []int64{}},
		{"status=all&q=TYPEERROR", []int64{1, 5}},
		{"status=all&q=" + url.QueryEscape("%"), []int64{2}},
		{"status=all&q=_", []int64{3}},
		{"status=all&q=" + url.QueryEscape(`\`), []int64{4}},
		{"status=all&q=main", []int64{1}}, // culprit
		{"status=all&q=nomatch", []int64{}},
		// env: lists, sorts and counts come from that environment
		{"status=all&env=staging", []int64{1, 3}},
		{"status=all&env=production", []int64{5, 2, 1, 4}},
		{"status=all&env=production&sort=events", []int64{1, 5, 4, 2}},
		{"status=all&env=production&sort=firstSeen", []int64{5, 2, 1, 4}},
		{"status=all&env=nope", []int64{}},
	}
	for _, c := range cases {
		if got := list(c.query); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.query, got, c.want)
		}
	}
	// With env, eventCount and times are that environment's.
	staging := apiGet[issuePage](e, b+"/issues?env=staging", u).Issues
	if len(staging) != 1 || staging[0].EventCount != 1 || !staging[0].LastSeen.Equal(now.Add(-time.Minute)) {
		t.Fatalf("staging: %+v", staging)
	}
	if all := apiGet[issuePage](e, b+"/issues", u).Issues; all[0].EventCount != 3 {
		t.Fatalf("eventCount without env: %d", all[0].EventCount)
	}

	for _, q := range []string{"status=open", "level=critical", "sort=name", "order=up", "limit=0", "limit=101", "limit=x", "cursor=nope",
		"cursor=" + url.QueryEscape(*cursor(time.Now(), "not-a-uuid")), "sort=events&cursor=" + *cursor(time.Now(), "0190d3a1-0000-7000-8000-000000000000")} {
		e.want("GET", b+"/issues?"+q, u, nil, 422)
	}
	for _, q := range []string{"/issues/abc", "/issues/1a", "/issues/-1", "/issues/99", "/issues/abc/events", "/issues/99/events/latest"} {
		e.want("GET", b+q, u, nil, 404)
	}
	e.want("GET", b+"/events?limit=500", u, nil, 422)
}

func TestAPIPagination(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	pid, b, u := o.projects["web"], o.base("web"), o.owner
	ts := time.Now().Truncate(time.Second).Add(-time.Hour)
	var issue1 string
	for n := range int64(7) {
		id := e.issue(pid, n+1, apiIssue{"Same", "c", "error", "unresolved"})
		for range 2 { // same time, same count: every sort value ties
			e.event(id, ts, "production", "", nil)
		}
		if n == 0 {
			issue1 = id
		}
	}
	for _, q := range []string{"sort=lastSeen", "sort=firstSeen", "sort=events", "env=production", "env=production&sort=events", "sort=events&order=asc", "order=asc", "sort=users"} {
		seen := []int64{}
		path := b + "/issues?limit=3&" + q
		for pages := 0; ; pages++ {
			p := apiGet[issuePage](e, path, u)
			seen = append(seen, numbers(p.Issues)...)
			if p.NextCursor == nil {
				break
			}
			if pages > 5 {
				t.Fatalf("%s: too many pages", q)
			}
			path = b + "/issues?limit=3&" + q + "&cursor=" + *p.NextCursor
		}
		slices.Sort(seen)
		if !slices.Equal(seen, []int64{1, 2, 3, 4, 5, 6, 7}) {
			t.Fatalf("%s: got %v", q, seen)
		}
	}
	// Events with tied timestamps, issue-scoped and project-wide.
	for range 5 {
		e.event(issue1, ts, "staging", "", nil)
	}
	for _, c := range []struct {
		path string
		want int
	}{{"/issues/1/events?limit=2", 7}, {"/events?limit=4", 19}, {"/events?limit=4&env=staging", 5}} {
		ids := map[string]bool{}
		path := b + c.path
		for {
			p := apiGet[eventPage](e, path, u)
			for _, ev := range p.Events {
				if ids[ev.EventID] {
					t.Fatalf("%s: duplicate %s", c.path, ev.EventID)
				}
				ids[ev.EventID] = true
			}
			if p.NextCursor == nil {
				break
			}
			path = b + c.path + "&cursor=" + *p.NextCursor
		}
		if len(ids) != c.want {
			t.Fatalf("%s: %d events, want %d", c.path, len(ids), c.want)
		}
	}
}

func TestAPIEvents(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	pid, b, u := o.projects["web"], o.base("web"), o.owner
	id := e.issue(pid, 1, apiIssue{"TypeError: x is undefined", "main", "error", "unresolved"})
	ts := time.Now().Truncate(time.Second).Add(-time.Hour)
	// e0 oldest ... e4 newest; e1 and e2 share a timestamp (ordered by row id).
	var ids []string
	for i, x := range []struct {
		at  time.Duration
		env string
	}{{0, "production"}, {time.Minute, "staging"}, {time.Minute, "production"}, {2 * time.Minute, "staging"}, {3 * time.Minute, "production"}} {
		ids = append(ids, e.event(id, ts.Add(x.at), x.env, "", func(ev *Event) { ev.Extra = map[string]any{"i": i} }))
	}
	nav := func(path string) eventDetail {
		t.Helper()
		return apiGet[eventDetail](e, b+"/issues/1/events/"+path, u)
	}
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	// position: 1 = latest; count: the stored events (in env).
	check := func(env, which, want, prev, next string, position, count int64) {
		t.Helper()
		d := nav(which + env)
		if d.Event.EventID != want || str(d.PrevEventID) != prev || str(d.NextEventID) != next || d.Position != position || d.EventCount != count {
			t.Fatalf("%s%s: got %s prev %s next %s at %d of %d, want %s %s %s at %d of %d", which, env, d.Event.EventID, str(d.PrevEventID), str(d.NextEventID),
				d.Position, d.EventCount, want, prev, next, position, count)
		}
	}
	check("", "latest", ids[4], ids[3], "", 1, 5)
	check("", "oldest", ids[0], "", ids[1], 5, 5)
	check("", ids[1], ids[1], ids[0], ids[2], 4, 5)
	check("", ids[2], ids[2], ids[1], ids[3], 3, 5)
	check("", strings.ToUpper(ids[2]), ids[2], ids[1], ids[3], 3, 5)
	check("?env=production", "latest", ids[4], ids[2], "", 1, 3)
	check("?env=production", ids[2], ids[2], ids[0], ids[4], 2, 3)
	check("?env=staging", "oldest", ids[1], "", ids[3], 2, 2)
	e.want("GET", b+"/issues/1/events/"+ids[1]+"?env=production", u, nil, 404)
	e.want("GET", b+"/issues/1/events/latest?env=nope", u, nil, 404)
	for _, bad := range []string{"newest", "123", ids[0] + "0", "zz" + ids[0][2:]} {
		e.want("GET", b+"/issues/1/events/"+bad, u, nil, 404)
	}
	if d := nav(ids[3]); d.Event.Extra["i"] != float64(3) || len(d.Event.Exceptions) != 2 || d.Event.Exceptions[1].Stacktrace.Frames[0].Function != "main" {
		t.Fatalf("event data not returned as stored: %+v", d.Event)
	}

	// Summaries: message and user label.
	id2 := e.issue(pid, 2, apiIssue{"Log message", "", "info", "unresolved"})
	long := strings.Repeat("é", 250)
	e.event(id2, ts.Add(10*time.Minute), "", "", func(ev *Event) {
		ev.Exceptions, ev.Message, ev.User = nil, long, map[string]any{"username": "bob", "ip_address": "10.0.0.1"}
	})
	e.event(id2, ts.Add(9*time.Minute), "", "", func(ev *Event) {
		ev.Exceptions = []Exception{{Type: "ValueError"}}
		ev.User = map[string]any{"id": 42.0}
	})
	e.event(id2, ts.Add(8*time.Minute), "", "", func(ev *Event) { ev.Exceptions, ev.Message, ev.User = nil, "hello", nil })
	ev := apiGet[eventPage](e, b+"/issues/2/events", u).Events
	if len(ev) != 3 || ev[0].Message != strings.Repeat("é", 200) || str(ev[0].User) != "bob" ||
		ev[1].Message != "ValueError" || str(ev[1].User) != "42" ||
		ev[2].Message != "hello" || ev[2].User != nil || ev[0].IssueNumber != 0 {
		t.Fatalf("summaries: %+v", ev)
	}
	all := apiGet[eventPage](e, b+"/events", u).Events
	if len(all) != 8 || all[0].IssueNumber != 2 || all[0].IssueTitle != "Log message" || all[3].Message != "TypeError: x is undefined" ||
		str(all[3].User) != "u-1" || all[3].Environment != "production" {
		t.Fatalf("project events: %+v", all[:4])
	}
	for _, c := range []struct {
		q    string
		want int
	}{{"hello", 1}, {"x is UNDEFINED", 5}, {"typeerror", 5}, {"%", 0}, {"_", 0}} {
		if got := len(apiGet[eventPage](e, b+"/events?q="+url.QueryEscape(c.q), u).Events); got != c.want {
			t.Errorf("events q=%q: %d, want %d", c.q, got, c.want)
		}
	}

	// Exact filters: tag, client IP (client.ip or user.ip_address), release.
	e.event(id2, ts.Add(11*time.Minute), "", "web@2", func(ev *Event) {
		ev.Tags = [][2]string{{"browser", "Chrome 131"}, {"user", "id:7"}}
		ev.Client = &Client{IP: "203.0.113.9"}
	})
	for _, c := range []struct {
		q    string
		want int
	}{{"tag=browser:Chrome+131", 1}, {"tag=user:id:7", 1}, {"tag=browser:Chrome+131&tag=user:id:8", 0}, {"tag=browser:Firefox", 0},
		{"ip=203.0.113.9", 1}, {"ip=10.0.0.1", 1}, {"ip=10.0.0.2", 0}, {"release=web@2", 1}} {
		if got := len(apiGet[eventPage](e, b+"/events?"+c.q, u).Events); got != c.want {
			t.Errorf("events %s: %d, want %d", c.q, got, c.want)
		}
	}
	if got := len(apiGet[eventPage](e, b+"/issues/2/events?tag=user:id:7", u).Events); got != 1 {
		t.Errorf("issue events tag filter: %d", got)
	}
	e.want("GET", b+"/events?tag=nocolon", u, nil, 422)

	// issue=<short ID>: the events of one issue on the org-wide list.
	if got := apiGet[eventPage](e, b+"/events?issue=web-2", u).Events; len(got) != 4 || got[0].IssueNumber != 2 {
		t.Errorf("events issue=WEB-2: %+v", got)
	}
	e.want("GET", b+"/events?issue=nope", u, nil, 422)
	e.want("GET", b+"/events?issue=API-1", u, nil, 422) // no such project in view

	// Issues carry their short ID and dashboard URL.
	if is := apiGet[issuePage](e, b+"/issues", u).Issues; len(is) == 0 || is[0].ShortID != "WEB-"+strconv.FormatInt(is[0].Number, 10) ||
		!strings.HasSuffix(is[0].URL, "/errors/issues/"+is[0].ShortID) {
		t.Errorf("shortId/url: %+v", is)
	}
}

func TestCompactEvent(t *testing.T) {
	ev := Event{
		EventID: "e", Modules: map[string]string{"react": "19"},
		Exceptions: []Exception{{Type: "TypeError", Stacktrace: &Stacktrace{Frames: []Frame{
			{Function: "lib", Vars: map[string]any{"a": 1}},
			{Function: "outer", InApp: true, Vars: map[string]any{"b": 2}},
			{Function: "inner", InApp: true, Vars: map[string]any{"c": 3}},
		}}}},
		Threads: []Thread{{Stacktrace: &Stacktrace{Frames: []Frame{{Function: "x", Vars: map[string]any{"d": 4}}, {Function: "y"}}}}},
	}
	for i := range 40 {
		ev.Breadcrumbs = append(ev.Breadcrumbs, Breadcrumb{Message: strconv.Itoa(i)})
	}
	data, _ := json.Marshal(ev)
	out, err := compactEvent(data)
	if err != nil {
		t.Fatal(err)
	}
	var got Event
	_ = json.Unmarshal(out, &got)
	fr := got.Exceptions[0].Stacktrace.Frames
	if len(fr) != 2 || fr[0].Function != "outer" || fr[0].Vars != nil || fr[1].Vars["c"] != float64(3) {
		t.Errorf("exception frames: %+v", fr)
	}
	if th := got.Threads[0].Stacktrace.Frames; len(th) != 2 || th[0].Vars != nil { // no in-app frame: all kept
		t.Errorf("thread frames: %+v", th)
	}
	if len(got.Breadcrumbs) != compactBreadcrumbs || got.Breadcrumbs[0].Message != "10" || got.Modules != nil {
		t.Errorf("breadcrumbs %d, modules %v", len(got.Breadcrumbs), got.Modules)
	}
}

// A project whose Errors ingest key was used (the SDK's sessions) counts as set up before its first error;
// an upload key or another product's key does not.
func TestOverviewSetUpByKeyUse(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	pid, b := o.projects["web"], o.base("web")
	key := func(module, kind string, used bool) {
		e.exec(`INSERT INTO tenancy.api_keys (project_id, name, prefix, key_hash, module, kind, last_used_at)
			VALUES ($1, 'k', 'pwk_x', $2, $3, $4, CASE WHEN $5 THEN now() END)`, pid, []byte(apiUniq()), module, kind, used)
	}
	key("errors", "ingest", false)
	key("errors", "upload", true)
	key("observe", "ingest", true)
	if ov := apiGet[Overview](e, b+"/overview", o.owner); ov.SetUp {
		t.Fatal("set up without an used Errors ingest key")
	}
	key("errors", "ingest", true)
	if ov := apiGet[Overview](e, b+"/overview", o.owner); !ov.SetUp {
		t.Fatal("not set up after the ingest key was used")
	}
}

func TestAPIOverviewAndDetail(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	pid, b, u := o.projects["web"], o.base("web"), o.owner
	now := time.Now()
	hour := func(d time.Duration) time.Time { return now.Add(-d).UTC().Truncate(time.Hour) }

	busy := e.issue(pid, 1, apiIssue{"Busy", "", "error", "unresolved"})
	for i := range 5 {
		e.event(busy, now.Add(-90*time.Minute), "production", "", func(ev *Event) {
			ev.Tags = [][2]string{{"browser", []string{"Chrome", "Chrome", "Firefox", "Safari", "Edge"}[i]}, {"os", "Linux"}}
		})
	}
	e.event(busy, now.Add(-5*time.Hour), "staging", "", nil)
	e.event(busy, now.Add(-72*time.Hour), "production", "", nil) // outside 24h, inside 30d
	quiet := e.issue(pid, 2, apiIssue{"Quiet", "", "error", "unresolved"})
	e.event(quiet, now.Add(-30*time.Hour), "production", "", nil) // not new, no events in 24h
	e.event(quiet, now.Add(-10*time.Minute), "staging", "", nil)
	resolved := e.issue(pid, 3, apiIssue{"Resolved", "", "error", "resolved"})
	for range 9 {
		e.event(resolved, now.Add(-time.Minute), "production", "", nil)
	}

	ov := apiGet[Overview](e, b+"/overview", u)
	if ov.Unresolved != 2 || ov.NewIssues24h != 1 || ov.Events24h != 16 {
		t.Fatalf("overview: %+v", ov)
	}
	if !slices.Equal(numbers(ov.TopIssues), []int64{1, 2}) {
		t.Fatalf("top issues: %v", numbers(ov.TopIssues))
	}
	if len(ov.Hourly) != 24 || !ov.Hourly[23].T.Equal(hour(0)) || !ov.Hourly[0].T.Equal(hour(23*time.Hour)) {
		t.Fatalf("hourly range: %v .. %v", ov.Hourly[0].T, ov.Hourly[len(ov.Hourly)-1].T)
	}
	want := map[int64]int64{hour(90 * time.Minute).Unix(): 5, hour(5 * time.Hour).Unix(): 1, hour(10 * time.Minute).Unix(): 1}
	want[hour(time.Minute).Unix()] += 9
	var sum int64
	for _, bk := range ov.Hourly {
		if bk.Count != want[bk.T.Unix()] {
			t.Fatalf("bucket %v: %d, want %d", bk.T, bk.Count, want[bk.T.Unix()])
		}
		sum += bk.Count
	}
	if sum != 16 {
		t.Fatalf("bucket sum %d", sum)
	}

	ov = apiGet[Overview](e, b+"/overview?env=staging", u)
	if ov.Unresolved != 2 || ov.NewIssues24h != 2 || ov.Events24h != 2 || !slices.Equal(numbers(ov.TopIssues), []int64{2, 1}) { // tie: newest issue first
		t.Fatalf("staging overview: %+v", ov)
	}
	ov = apiGet[Overview](e, b+"/overview?env=production", u)
	if ov.Unresolved != 2 || ov.NewIssues24h != 1 || ov.Events24h != 14 || !slices.Equal(numbers(ov.TopIssues), []int64{1}) {
		t.Fatalf("production overview: %+v", ov)
	}
	if ov = apiGet[Overview](e, b+"/overview?env=nope", u); ov.Unresolved != 0 || ov.Events24h != 0 || len(ov.Hourly) != 24 || len(ov.TopIssues) != 0 || !ov.SetUp { // set up: any environment
		t.Fatalf("unknown env overview: %+v", ov)
	}

	d := apiGet[IssueDetail](e, b+"/issues/1", u)
	if d.Issue.EventCount != 7 || len(d.Environments) != 2 || d.Environments[0].Name != "production" || d.Environments[0].EventCount != 6 {
		t.Fatalf("detail: %+v", d)
	}
	// Both keys occur 7 times: ordered by key.
	if len(d.Tags) != 2 || d.Tags[1].Key != "os" || d.Tags[1].Values[0] != (TagValue{"Linux", 7}) ||
		d.Tags[0].Key != "browser" || len(d.Tags[0].Values) != 4 || d.Tags[0].Values[0] != (TagValue{"Chrome", 4}) {
		t.Fatalf("tags: %+v", d.Tags)
	}
	if len(d.Hourly) != 24 || len(d.Daily) != 30 || !d.Daily[29].T.Equal(now.UTC().Truncate(24*time.Hour)) {
		t.Fatalf("detail buckets: %d %d", len(d.Hourly), len(d.Daily))
	}
	var daily int64
	for _, bk := range d.Daily {
		daily += bk.Count
		if bk.T.Equal(now.Add(-72*time.Hour).UTC().Truncate(24*time.Hour)) && bk.Count != 1 {
			t.Fatalf("3 days ago: %d", bk.Count)
		}
	}
	if daily != 7 {
		t.Fatalf("daily sum %d", daily)
	}
	d = apiGet[IssueDetail](e, b+"/issues/1?env=staging", u)
	if d.Issue.EventCount != 1 || len(d.Environments) != 2 || len(d.Tags) != 2 || d.Tags[0].Values[0] != (TagValue{"Chrome", 1}) {
		t.Fatalf("staging detail: %+v", d)
	}
	if d = apiGet[IssueDetail](e, b+"/issues/3?env=staging", u); d.Issue.EventCount != 0 || len(d.Tags) != 0 {
		t.Fatalf("detail in an env without events: %+v", d)
	}
}

func TestAPIReleases(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	pid, b, u := o.projects["web"], o.base("web"), o.owner
	now := time.Now().Truncate(time.Second)
	i1 := e.issue(pid, 1, apiIssue{"A", "", "error", "unresolved"})
	e.event(i1, now.Add(-3*time.Hour), "production", "1.0", nil)
	e.event(i1, now.Add(-1*time.Hour), "staging", "1.1", nil)
	i2 := e.issue(pid, 2, apiIssue{"B", "", "error", "unresolved"})
	e.event(i2, now.Add(-2*time.Hour), "staging", "1.1", nil)
	e.event(i2, now.Add(-30*time.Minute), "production", "1.1", nil)
	i3 := e.issue(pid, 3, apiIssue{"C", "", "error", "unresolved"})
	e.event(i3, now.Add(-4*time.Hour), "production", "", nil) // no release

	type rel struct {
		v      string
		events int64
		newI   int64
	}
	get := func(q string) []rel {
		out := []rel{}
		for _, r := range apiGet[struct{ Releases []Release }](e, b+"/releases"+q, u).Releases {
			out = append(out, rel{r.Version, r.EventCount, r.NewIssues})
		}
		return out
	}
	if got := get(""); !slices.Equal(got, []rel{{"1.1", 3, 1}, {"1.0", 1, 1}}) {
		t.Fatalf("releases: %+v", got)
	}
	if got := get("?env=production"); !slices.Equal(got, []rel{{"1.1", 1, 1}, {"1.0", 1, 1}}) {
		t.Fatalf("production releases: %+v", got)
	}
	if got := get("?env=staging"); !slices.Equal(got, []rel{{"1.1", 2, 1}}) {
		t.Fatalf("staging releases: %+v", got)
	}
	r := apiGet[struct{ Releases []Release }](e, b+"/releases?env=staging", u).Releases[0]
	if !r.FirstSeen.Equal(now.Add(-2*time.Hour)) || !r.LastSeen.Equal(now.Add(-time.Hour)) {
		t.Fatalf("staging 1.1 seen: %v %v", r.FirstSeen, r.LastSeen)
	}
	if got := get("?env=nope"); len(got) != 0 {
		t.Fatalf("unknown env: %+v", got)
	}

	// One release: its rows, environments and days; issues new in it via firstRelease:.
	base := "/api/v1/orgs/" + o.slug + "/errors"
	d := apiGet[ReleaseDetail](e, base+"/releases/1.1", u)
	if len(d.Releases) != 1 || d.Releases[0].EventCount != 3 || d.Releases[0].NewIssues != 1 || d.Releases[0].Project != "web" {
		t.Fatalf("release detail: %+v", d.Releases)
	}
	if len(d.Environments) != 2 || d.Environments[0].Name != "staging" || d.Environments[0].EventCount != 2 || len(d.Daily) != 30 {
		t.Fatalf("release environments %+v, %d days", d.Environments, len(d.Daily))
	}
	var sum int64
	for _, b := range apiGet[ReleaseDetail](e, base+"/releases/1.1?env=production", u).Daily {
		sum += b.Count
	}
	if sum != 1 {
		t.Fatalf("production days sum %d", sum)
	}
	e.want("GET", base+"/releases/9.9", u, nil, 404)
	if got := numbers(apiGet[issuePage](e, base+"/issues?status=all&q=firstRelease:1.1", u).Issues); !slices.Equal(got, []int64{2}) {
		t.Fatalf("new in 1.1: %v", got)
	}
	e.exec(`UPDATE errors.issues SET first_seen = now() - interval '3 days' WHERE id = $1`, i1)
	if got := numbers(apiGet[issuePage](e, base+"/issues?status=all&sort=firstSeen&q=age:-24h", u).Issues); !slices.Equal(got, []int64{2, 3}) {
		t.Fatalf("new in 24h: %v", got)
	}
	e.want("GET", base+"/issues?q=age:yesterday", u, nil, 422)
	// Another org's member, and the same version in another org, stay apart.
	o2 := e.org("web")
	e.event(e.issue(o2.projects["web"], 1, apiIssue{"X", "", "error", "unresolved"}), now, "production", "1.1", nil)
	e.want("GET", base+"/releases/1.1", o2.owner, nil, 404)
	if d := apiGet[ReleaseDetail](e, base+"/releases/1.1", u); d.Releases[0].EventCount != 3 {
		t.Fatalf("other org leaked: %+v", d.Releases)
	}
	// Events of one user (id, email or username).
	e.event(i3, now, "production", "", func(ev *Event) { ev.User = map[string]any{"id": "u-2", "email": "b@example.com"} })
	for _, q := range []string{"u-2", "b@example.com"} {
		if evs := apiGet[eventPage](e, base+"/events?user="+q, u).Events; len(evs) != 1 {
			t.Fatalf("events of user %s: %d", q, len(evs))
		}
	}
}
