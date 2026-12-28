// SPDX-License-Identifier: AGPL-3.0-only

package usage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id, InstanceAdmin: r.Header.Get("X-Test-Admin") == "1"}, nil
}

type recorder struct {
	mu     sync.Mutex
	events []kernel.AuditEvent
}

func (a *recorder) Record(_ context.Context, e kernel.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

// gauger is a stand-in product module with a monitors gauge.
type gauger struct{ n map[string]int64 }

func (gauger) Info() kernel.Info                { return kernel.Info{ID: "uptime"} }
func (gauger) Migrations() fs.FS                { return nil }
func (gauger) Permissions() []kernel.Permission { return nil }
func (gauger) Register(*kernel.Router) error    { return nil }
func (g gauger) Gauges(_ context.Context, orgID string) (map[string]map[string]int64, error) {
	out := map[string]map[string]int64{}
	for p, n := range g.n {
		out[p] = map[string]int64{"monitors": n}
	}
	return out, nil
}

type env struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
	ten  *tenancy.Module
	aud  *recorder
	m    *Module
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	aud := &recorder{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: aud, Mail: kernel.NopMailer{}}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	m := New(deps)
	m.SetTenancy(ten)
	if err := p.Add(au, ten, m); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, pool: pool, ten: ten, aud: aud, m: m}
}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *env) user() string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, 'Test') RETURNING id::text`,
		uniq()+"@example.com").Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) do(method, path, user string, admin bool, body any, code int) []byte {
	e.t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("X-Requested-With", "pulseward")
	req.Header.Set("X-Test-User", user)
	if admin {
		req.Header.Set("X-Test-Admin", "1")
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != code {
		e.t.Fatalf("%s %s: got %d %s, want %d", method, path, rec.Code, rec.Body, code)
	}
	return rec.Body.Bytes()
}

type org struct {
	kernel.Org
	owner   string
	project string // ID
}

func (e *env) org() org {
	e.t.Helper()
	o := org{owner: e.user()}
	slug := "u-" + uniq()
	e.do("POST", "/api/v1/orgs", o.owner, false, map[string]string{"name": "Org " + slug, "slug": slug}, 201)
	ko, err := e.ten.Org(context.Background(), slug)
	if err != nil {
		e.t.Fatal(err)
	}
	o.Org = ko
	e.do("POST", "/api/v1/orgs/"+slug+"/projects", o.owner, false, map[string]string{"name": "Web", "slug": "web"}, 201)
	p, err := e.ten.Project(context.Background(), ko, "web")
	if err != nil {
		e.t.Fatal(err)
	}
	o.project = p.ID
	return o
}

func (e *env) usage(o org, user string) (out struct {
	Rows   []row
	Used   map[string]int64
	Limits map[string]limit
}) {
	e.t.Helper()
	if err := json.Unmarshal(e.do("GET", "/api/v1/orgs/"+o.Slug+"/usage", user, false, nil, 200), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestMeterAndQuota(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, b := e.org(), e.org()
	admin := e.user()

	e.m.Record(a.ID, a.project, "errors", kernel.UnitEvents, 3)
	e.m.Record(a.ID, a.project, "observe", kernel.UnitLogs, 100)
	e.m.Record(a.ID, a.project, "observe", kernel.UnitTraces, 50)
	e.m.Record(b.ID, b.project, "errors", kernel.UnitEvents, 7)
	if err := e.m.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	e.m.Record(a.ID, a.project, "errors", kernel.UnitEvents, 1) // upsert adds
	if err := e.m.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	u := e.usage(a, a.owner)
	if u.Used["errors"] != 4 || u.Used["observe"] != 150 || u.Used["security"] != 0 {
		t.Fatalf("used = %v", u.Used)
	}
	if len(u.Rows) != 3 {
		t.Fatalf("rows = %+v", u.Rows) // b's row is not visible
	}

	// A quota of 5 error events: one more fits, then refused; b and other modules are unaffected.
	e.do("PUT", "/api/v1/usage/admin/orgs/"+a.ID+"/limits", admin, true,
		map[string]any{"limits": map[string]any{"errors": map[string]any{"quota": 5}}}, 200)
	if ok, _ := e.m.Admit(a.ID, "errors"); !ok {
		t.Fatal("4 of 5 used: want admitted")
	}
	e.m.Record(a.ID, a.project, "errors", kernel.UnitEvents, 1) // counted before the next flush
	ok, retry := e.m.Admit(a.ID, "errors")
	if ok || retry <= 0 || retry > maxRetryAfter {
		t.Fatalf("5 of 5 used: got %v %v", ok, retry)
	}
	if ok, _ := e.m.Admit(a.ID, "observe"); !ok {
		t.Fatal("observe has no quota")
	}
	if ok, _ := e.m.Admit(b.ID, "errors"); !ok {
		t.Fatal("other org has no quota")
	}
	// After a flush and refresh (another instance's view) the total stays.
	if err := e.m.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.m.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.m.Admit(a.ID, "errors"); ok {
		t.Fatal("after refresh: want refused")
	}
	// So does a start: Load runs before the first request.
	started := New(e.m.deps)
	if err := started.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, _ := started.Admit(a.ID, "errors"); ok {
		t.Fatal("after a start: want refused")
	}
	// Raising the quota applies at once.
	e.do("PUT", "/api/v1/usage/admin/orgs/"+a.ID+"/limits", admin, true,
		map[string]any{"limits": map[string]any{"errors": map[string]any{"quota": 100}}}, 200)
	if ok, _ := e.m.Admit(a.ID, "errors"); !ok {
		t.Fatal("raised quota: want admitted")
	}
}

func TestAdminOnlyAndAudited(t *testing.T) {
	e := setup(t)
	a := e.org()
	admin := e.user()
	path := "/api/v1/usage/admin/orgs/" + a.ID + "/limits"
	body := map[string]any{"limits": map[string]any{"uptime": map[string]any{"quota": 3, "retentionDays": 7}, sourceMaps: map[string]any{"quota": 2 << 30}}}
	e.do("GET", "/api/v1/usage/admin/orgs", a.owner, false, nil, 404) // an org owner is not an instance admin
	e.do("PUT", path, a.owner, false, body, 404)
	e.do("PUT", path, admin, true, map[string]any{"limits": map[string]any{"errors": map[string]any{"quota": -1}, "nope": map[string]any{}}}, 422)
	e.do("PUT", path, admin, true, map[string]any{"limits": map[string]any{sourceMaps: map[string]any{"retentionDays": 7}}}, 422)
	e.do("PUT", path, admin, true, body, 200)
	if n, ok, err := e.m.Limit(context.Background(), a.ID, sourceMaps); err != nil || !ok || n != 2<<30 {
		t.Fatalf("source maps Limit = %d %v %v", n, ok, err)
	}

	var list struct {
		Orgs []struct {
			ID     string
			Limits map[string]limit
		}
	}
	if err := json.Unmarshal(e.do("GET", "/api/v1/usage/admin/orgs", admin, true, nil, 200), &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, o := range list.Orgs {
		if o.ID == a.ID {
			found = o.Limits["uptime"].Quota != nil && *o.Limits["uptime"].Quota == 3
		}
	}
	if !found {
		t.Fatalf("org limits not listed: %+v", list.Orgs)
	}
	if n, ok, err := e.m.Limit(context.Background(), a.ID, "uptime"); err != nil || !ok || n != 3 {
		t.Fatalf("Limit = %d %v %v", n, ok, err)
	}
	if _, ok, _ := e.m.Limit(context.Background(), a.ID, "errors"); ok {
		t.Fatal("errors: want unlimited")
	}
	e.aud.mu.Lock()
	defer e.aud.mu.Unlock()
	last := e.aud.events[len(e.aud.events)-1]
	if last.Action != "usage.limits.updated" || last.OrgID != a.ID || last.Meta["old"] == nil || last.Meta["new"] == nil {
		t.Fatalf("audit = %+v", last)
	}
}

// Instance-wide sizes: instance admins only, never an org's owner.
func TestAdminStorage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.org()
	path := "/api/v1/usage/admin/storage"
	e.do("GET", path, a.owner, false, nil, 404)
	e.do("GET", path, "", false, nil, 401)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	drop := func() { _, _ = e.pool.Exec(ctx, "DROP SCHEMA IF EXISTS usage_storage_test CASCADE") }
	drop()
	t.Cleanup(drop)
	sql := "CREATE SCHEMA usage_storage_test; CREATE TABLE usage_storage_test.a (t timestamptz, x text) PARTITION BY RANGE (t);"
	for _, d := range []time.Time{today, today.AddDate(0, 0, 1), today.AddDate(0, 0, -storageDays)} {
		sql += fmt.Sprintf("CREATE TABLE usage_storage_test.%s PARTITION OF usage_storage_test.a FOR VALUES FROM ('%s') TO ('%s');",
			partition.Name("a", d), d.Format(time.RFC3339), d.AddDate(0, 0, 1).Format(time.RFC3339))
	}
	if _, err := e.pool.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO usage_storage_test.a SELECT $1::timestamptz + d * interval '1 day', repeat('x', 1000)
		FROM generate_series(1, 5000), unnest(ARRAY[0, 1]) d`, today); err != nil {
		t.Fatal(err)
	}

	// The history: today's measurement replaces the one before, days past the window go.
	if _, err := e.pool.Exec(ctx, `INSERT INTO usage.storage_daily VALUES ($1, 'usage_storage_test', 1), ($2, 'usage_storage_test', 5), ($3, 'usage_storage_test', 1)
		ON CONFLICT (day, module) DO UPDATE SET bytes = EXCLUDED.bytes`, today, today.AddDate(0, 0, -1), today.AddDate(0, 0, -historyDays)); err != nil {
		t.Fatal(err)
	}
	e.m.measure(ctx)

	type size struct {
		ID, Name, Day, Module string
		Bytes                 int64
	}
	var got struct {
		Database                       int64
		Modules, Tables, Days, History []size
	}
	if err := json.Unmarshal(e.do("GET", path, e.user(), true, nil, 200), &got); err != nil {
		t.Fatal(err)
	}
	var sum, schema, table int64
	for _, s := range got.Modules {
		sum += s.Bytes
		if s.ID == "usage_storage_test" {
			schema = s.Bytes
		}
	}
	for _, s := range got.Tables {
		if s.Name == "usage_storage_test.a" {
			table = s.Bytes
		}
	}
	if schema < 10_000_000 || table != schema || got.Database <= sum || len(got.Tables) > maxAdminTables {
		t.Fatalf("schema %d, table %d, sum %d: %+v", schema, table, sum, got)
	}
	var days []size
	for _, s := range got.Days {
		if s.Module == "usage_storage_test" {
			days = append(days, s)
		}
	}
	if len(days) != 1 || days[0].Day != today.Format(time.DateOnly) || days[0].Bytes < 5_000_000 || days[0].Bytes >= schema {
		t.Fatalf("days = %+v, want today only (neither tomorrow nor beyond the window)", days)
	}
	var history []size
	rest := false
	for _, s := range got.History {
		if s.Module == "usage_storage_test" {
			history = append(history, s)
		}
		rest = rest || s.Module == "pg_catalog" && s.Bytes > 0
	}
	if len(history) != 2 || history[0].Bytes != 5 || history[1].Bytes != schema || !rest {
		t.Fatalf("history = %+v, rest %v, want yesterday's 5 and today's %d", history, rest, schema)
	}
}

func TestOrgUsageIsolation(t *testing.T) {
	e := setup(t)
	a, b := e.org(), e.org()
	e.do("GET", "/api/v1/orgs/"+b.Slug+"/usage", a.owner, false, nil, 404) // not a member
	member := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, a.ID, member); err != nil {
		t.Fatal(err)
	}
	e.do("GET", "/api/v1/orgs/"+a.Slug+"/usage", member, false, nil, 404) // admins only
	e.usage(a, a.owner)
}

func TestRetentionAndGauges(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, b := e.org(), e.org()
	admin := e.user()
	e.do("PUT", "/api/v1/usage/admin/orgs/"+a.ID+"/limits", admin, true,
		map[string]any{"limits": map[string]any{"observe": map[string]any{"retentionDays": 3}}}, 200)
	e.do("PUT", "/api/v1/usage/admin/orgs/"+b.ID+"/limits", admin, true,
		map[string]any{"limits": map[string]any{"observe": map[string]any{"retentionDays": 30}}}, 200)
	rules, err := e.m.Retention(ctx, "observe", 14)
	if err != nil {
		t.Fatal(err)
	}
	days := map[string]int{}
	for _, r := range rules {
		for _, p := range r.ProjectIDs {
			days[p] = r.Days
		}
	}
	if _, hasB := days[b.project]; days[a.project] != 3 || hasB {
		t.Fatalf("rules = %+v (b's 30 days exceed the global 14)", rules)
	}

	e.m.SetModules([]kernel.Module{gauger{n: map[string]int64{a.project: 4}}})
	if u := e.usage(a, a.owner); u.Used["uptime"] != 4 {
		t.Fatalf("used = %v", u.Used)
	}
}

func TestRetryAfterCap(t *testing.T) {
	m := New(kernel.Deps{})
	q := int64(0)
	m.limits = map[string]map[string]limit{"o": {"errors": {Quota: &q}}}
	m.month = monthOf(time.Now())
	if ok, retry := m.Admit("o", "errors"); ok || retry > maxRetryAfter || retry <= 0 {
		t.Fatalf("quota 0: %v %v", ok, retry)
	}
}

// storer is a stand-in product module with stored data; it records each purge.
type storer struct {
	gauger
	purged []string // projectID kind before
}

func (s *storer) Stored(_ context.Context, projectID string) ([]kernel.Stored, error) {
	return []kernel.Stored{{Kind: "checks", Label: "Check results", Rows: 9, Bytes: 900}}, nil
}

func (s *storer) Purge(_ context.Context, projectID, kind string, before time.Time) (int64, error) {
	if kind != "checks" {
		return 0, kernel.ErrNotFound
	}
	s.purged = append(s.purged, projectID+" "+kind+" "+before.Format(time.DateOnly))
	return 9, nil
}

func TestProjectData(t *testing.T) {
	e := setup(t)
	a, b := e.org(), e.org()
	s := &storer{}
	e.m.SetModules([]kernel.Module{s})
	base := "/api/v1/orgs/" + a.Slug + "/usage/projects/web"

	var got struct {
		Project projectJSON
		Modules []struct {
			ID    string
			Kinds []kernel.Stored
		}
	}
	if err := json.Unmarshal(e.do("GET", base, a.owner, false, nil, 200), &got); err != nil {
		t.Fatal(err)
	}
	if got.Project.ID != a.project || len(got.Modules) != 1 || got.Modules[0].ID != "uptime" || got.Modules[0].Kinds[0].Rows != 9 || got.Modules[0].Kinds[0].Bytes != 900 {
		t.Fatalf("project data = %+v", got)
	}

	// Another org's owner, a member without the permission and unknown targets get 404; a bad date 422.
	e.do("GET", base, b.owner, false, nil, 404)
	e.do("DELETE", base+"/uptime/checks", b.owner, false, nil, 404)
	member := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, a.ID, member); err != nil {
		t.Fatal(err)
	}
	e.do("GET", base, member, false, nil, 404)
	e.do("DELETE", base+"/uptime/checks", member, false, nil, 404)
	e.do("DELETE", "/api/v1/orgs/"+a.Slug+"/usage/projects/nope/uptime/checks", a.owner, false, nil, 404)
	e.do("DELETE", base+"/errors/checks", a.owner, false, nil, 404)
	e.do("DELETE", base+"/uptime/nope", a.owner, false, nil, 404)
	e.do("DELETE", base+"/uptime/checks?before=yesterday", a.owner, false, nil, 422)
	if len(s.purged) != 0 {
		t.Fatalf("purged on refused requests: %v", s.purged)
	}

	// A purge of the same data still running refuses a second one (409).
	e.m.purging.Store(a.project+"/uptime/checks", struct{}{})
	e.do("DELETE", base+"/uptime/checks", a.owner, false, nil, 409)
	e.m.purging.Delete(a.project + "/uptime/checks")

	e.do("DELETE", base+"/uptime/checks?before=2026-11-01", a.owner, false, nil, 200)
	e.do("DELETE", base+"/uptime/checks", a.owner, false, nil, 200)
	want := []string{a.project + " checks 2026-11-01", a.project + " checks 9999-01-01"}
	if len(s.purged) != 2 || s.purged[0] != want[0] || s.purged[1] != want[1] {
		t.Fatalf("purged = %v, want %v", s.purged, want)
	}
	e.aud.mu.Lock()
	defer e.aud.mu.Unlock()
	last := e.aud.events[len(e.aud.events)-1]
	if last.Action != "usage.data.deleted" || last.ProjectID != a.project || last.Meta["kind"] != "checks" || last.Meta["deleted"] != int64(9) || last.Meta["before"] != nil {
		t.Fatalf("audit = %+v", last)
	}
}
