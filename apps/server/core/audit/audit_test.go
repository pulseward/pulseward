// SPDX-License-Identifier: AGPL-3.0-only

package audit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// fakeCore: X-Test-User signs in; every org slug resolves to orgs[slug]; Can allows "admin" only.
type fakeCore struct{ orgs map[string]string }

func (fakeCore) Authenticate(r *http.Request) (kernel.Principal, error) {
	if u := r.Header.Get("X-Test-User"); u != "" {
		return kernel.Principal{Kind: kernel.PrincipalUser, UserID: u}, nil
	}
	return kernel.Principal{}, kernel.ErrUnauthenticated
}
func (fakeCore) ResolveKey(context.Context, string, kernel.KeyKind, string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
}
func (f fakeCore) Org(_ context.Context, slug string) (kernel.Org, error) {
	if id, ok := f.orgs[slug]; ok {
		return kernel.Org{ID: id, Slug: slug}, nil
	}
	return kernel.Org{}, kernel.ErrNotFound
}
func (fakeCore) Project(context.Context, kernel.Org, string) (kernel.Project, error) {
	return kernel.Project{}, kernel.ErrNotFound
}
func (fakeCore) UserCan(context.Context, string, string, kernel.Org, *kernel.Project) (bool, error) {
	return false, nil
}

func (fakeCore) Can(_ context.Context, p kernel.Principal, perm string, _ kernel.Org, _ *kernel.Project) (bool, error) {
	return p.UserID == "admin" && perm == "audit.log.view", nil
}
func (fakeCore) InvitationEmail(context.Context, string) (string, error) {
	return "", kernel.ErrNotFound
}

type fakeDir struct{}

func (fakeDir) Users(_ context.Context, ids []string) (map[string]kernel.UserInfo, error) {
	out := map[string]kernel.UserInfo{}
	for _, id := range ids {
		out[id] = kernel.UserInfo{ID: id, Name: "Name " + id, Email: id + "@example.com"}
	}
	return out, nil
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// newEnv mounts the audit module on fake core services; orgs "a" and "b".
func newEnv(t *testing.T) (m *Module, mux *http.ServeMux, orgA, orgB string) {
	t.Helper()
	url := dbtest.URL(t)
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	orgA, orgB = uuid(), uuid()
	core := fakeCore{orgs: map[string]string{"a": orgA, "b": orgB}}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler)}
	m = New(deps)
	m.SetDirectory(fakeDir{})
	mux = http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	p.SetCore(core, core, core)
	if err := p.Add(m); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return m, mux, orgA, orgB
}

func TestAuditLog(t *testing.T) {
	ctx := context.Background()
	m, mux, orgA, orgB := newEnv(t)

	userCtx := func(id string) context.Context {
		c := kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id})
		return kernel.WithMeta(c, kernel.RequestMeta{IP: "203.0.113.7", UserAgent: "test-agent"})
	}
	// 5 events in A by two actors, one in B, one by a key, one without principal.
	for i := range 5 {
		actor := []string{"u1", "u2"}[i%2]
		m.Record(userCtx(actor), kernel.AuditEvent{Action: fmt.Sprintf("tenancy.thing_%d.done", i), OrgID: orgA,
			TargetType: "thing", TargetID: fmt.Sprint(i), Meta: map[string]any{"n": i}})
	}
	m.Record(userCtx("u1"), kernel.AuditEvent{Action: "tenancy.other.done", OrgID: orgB})
	m.Record(kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalKey, KeyID: "k1"}), kernel.AuditEvent{Action: "errors.event.received", OrgID: orgA})
	m.Record(ctx, kernel.AuditEvent{Action: "system.job.ran", OrgID: orgA})
	m.Record(ctx, kernel.AuditEvent{Action: "bad.org.id", OrgID: "not-a-uuid"}) // logged, never panics or fails

	type page struct {
		Events []struct {
			ID, Action, IP, UserAgent string
			Actor                     struct{ Type, ID, Name, Email string }
			Meta                      map[string]any
		}
		Next *string
	}
	get := func(user, query string) (int, page) {
		req := httptest.NewRequest("GET", "/api/v1/orgs/a/audit"+query, nil)
		req.Header.Set("X-Test-User", user)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var pg page
		_ = json.Unmarshal(rec.Body.Bytes(), &pg)
		return rec.Code, pg
	}

	if code, _ := get("someone", ""); code != 404 {
		t.Fatalf("without audit.log.view: %d", code)
	}
	// Pagination over all 7 A events in each order (default newest first).
	paged := func(order string) string {
		t.Helper()
		var actions []string
		cursor := ""
		for range 10 {
			code, pg := get("admin", "?limit=3"+order+cursor)
			if code != 200 {
				t.Fatalf("list %s: %d", order, code)
			}
			for _, e := range pg.Events {
				actions = append(actions, e.Action)
			}
			if pg.Next == nil {
				break
			}
			cursor = "&before=" + *pg.Next
		}
		return strings.Join(actions, ",")
	}
	newest := "system.job.ran,errors.event.received,tenancy.thing_4.done,tenancy.thing_3.done,tenancy.thing_2.done,tenancy.thing_1.done,tenancy.thing_0.done"
	byAction := "errors.event.received,system.job.ran,tenancy.thing_0.done,tenancy.thing_1.done,tenancy.thing_2.done,tenancy.thing_3.done,tenancy.thing_4.done"
	reverse := func(s string) string { p := strings.Split(s, ","); slices.Reverse(p); return strings.Join(p, ",") }
	for order, want := range map[string]string{
		"":                       newest,
		"&order=asc":             reverse(newest),
		"&sort=action&order=asc": byAction,
		"&sort=action":           reverse(byAction),
		"&sort=time&order=desc":  newest,
	} {
		if got := paged(order); got != want {
			t.Errorf("paged %q = %v", order, got)
		}
	}
	for _, q := range []string{"?sort=actor", "?order=up"} {
		if code, _ := get("admin", q); code != 422 {
			t.Errorf("%s: %d", q, code)
		}
	}

	_, pg := get("admin", "?action=tenancy.&actor=u1")
	if len(pg.Events) != 3 {
		t.Fatalf("filtered = %+v", pg.Events)
	}
	e := pg.Events[0]
	if e.Actor.Type != "user" || e.Actor.ID != "u1" || e.Actor.Name != "Name u1" || e.Actor.Email != "u1@example.com" ||
		e.IP != "203.0.113.7" || e.UserAgent != "test-agent" || e.Meta["n"] != float64(4) || pg.Next != nil {
		t.Errorf("event = %+v", e)
	}
	// LIKE wildcards in the prefix are literal.
	if _, pg := get("admin", "?action=tenancy.thing%25"); len(pg.Events) != 0 {
		t.Errorf("wildcard matched %d events", len(pg.Events))
	}
	if _, pg := get("admin", "?action=errors."); len(pg.Events) != 1 || pg.Events[0].Actor.Type != "key" || pg.Events[0].Actor.ID != "k1" {
		t.Errorf("key actor = %+v", pg.Events)
	}
	if _, pg := get("admin", "?action=system."); len(pg.Events) != 1 || pg.Events[0].Actor.Type != "system" {
		t.Errorf("system actor = %+v", pg.Events)
	}
	// Another org's event as cursor reveals nothing about its position (no rows instead of a page relative to it).
	var foreign string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT id::text FROM audit.events WHERE org_id = $1`, orgB).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if _, pg := get("admin", "?sort=action&order=asc&before="+foreign); len(pg.Events) != 0 {
		t.Errorf("foreign cursor returned %d events", len(pg.Events))
	}
	if code, _ := get("admin", "?before=nope"); code != 422 {
		t.Errorf("bad cursor: %d", code)
	}
	if code, _ := get("admin", "?limit=0"); code != 422 {
		t.Errorf("bad limit: %d", code)
	}
}

func (fakeCore) ProjectsWith(context.Context, kernel.Principal, string, kernel.Org) ([]kernel.Project, error) {
	return nil, nil
}

func TestAuditFiltersExportAccountEvents(t *testing.T) {
	ctx := context.Background()
	m, mux, orgA, _ := newEnv(t)
	member, outsider, late := uuid(), uuid(), uuid()
	joined := time.Now().Add(-time.Hour)
	m.SetMembers(func(_ context.Context, orgID string) (map[string]time.Time, error) {
		if orgID != orgA {
			return nil, nil
		}
		return map[string]time.Time{member: joined, late: time.Now().Add(time.Hour)}, nil
	})
	as := func(id string) context.Context {
		return kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id})
	}
	m.Record(as(member), kernel.AuditEvent{Action: "auth.user.signed_in", TargetType: "user", TargetID: member})
	m.Record(as(outsider), kernel.AuditEvent{Action: "auth.user.signed_in", TargetType: "user", TargetID: outsider})
	m.Record(as(late), kernel.AuditEvent{Action: "auth.user.signed_in", TargetType: "user", TargetID: late}) // before joining
	m.Record(as("admin"), kernel.AuditEvent{Action: "auth.user.disabled", TargetType: "user", TargetID: member})
	m.Record(as(member), kernel.AuditEvent{Action: "errors.thing.done", TargetType: "user", TargetID: member}) // no org, not auth.*
	m.Record(as(member), kernel.AuditEvent{Action: "tenancy.member.invited", OrgID: orgA, TargetType: "invitation", TargetID: "inv1",
		Meta: map[string]any{"note": "=HYPERLINK(1)"}})

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/v1/orgs/a"+path, nil)
		req.Header.Set("X-Test-User", "admin")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	actions := func(path string) []string {
		var pg struct {
			Events []struct{ Action, TargetID string }
		}
		rec := get(path)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &pg)
		var out []string
		for _, e := range pg.Events {
			out = append(out, e.Action)
		}
		return out
	}
	if got := strings.Join(actions("/audit"), ","); got != "tenancy.member.invited,auth.user.disabled,auth.user.signed_in" {
		t.Errorf("org log with account events = %s", got)
	}
	if got := actions("/audit?target=" + member); len(got) != 2 {
		t.Errorf("target filter = %v", got)
	}
	future := time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	if got := actions("/audit?from=" + future); len(got) != 0 {
		t.Errorf("from filter = %v", got)
	}
	if got := actions("/audit?to=" + future + "&action=tenancy."); len(got) != 1 {
		t.Errorf("to filter = %v", got)
	}
	if got := actions("/audit?target=inv1"); len(got) != 1 {
		t.Errorf("target = %v", got)
	}
	if rec := get("/audit?id=nope"); rec.Code != 422 {
		t.Errorf("bad id: %d", rec.Code)
	}
	if rec := get("/audit?from=yesterday"); rec.Code != 422 {
		t.Errorf("bad from: %d", rec.Code)
	}

	rec := get("/audit/export?format=csv&action=tenancy.")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("csv export: %d %v", rec.Code, rec.Header())
	}
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "time,action,") || !strings.Contains(lines[1], "tenancy.member.invited") {
		t.Errorf("csv = %q", rec.Body.String())
	}
	rec = get("/audit/export?format=json")
	var js struct {
		Events    []map[string]any
		Truncated bool
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &js); rec.Code != 200 || err != nil || len(js.Events) != 4 || js.Truncated {
		t.Errorf("json export: %d %s", rec.Code, rec.Body)
	}
	if rec := get("/audit/export?format=xml"); rec.Code != 422 {
		t.Errorf("bad format: %d", rec.Code)
	}
	// Exports are audited.
	if got := actions("/audit?action=audit.log.exported"); len(got) != 2 {
		t.Errorf("export audit entries = %v", got)
	}
	if csvSafe("=1+1") != "'=1+1" || csvSafe("-x") != "'-x" || csvSafe("ok") != "ok" {
		t.Error("csvSafe")
	}
}

func TestAuditRetention(t *testing.T) {
	m, _, orgA, _ := newEnv(t)
	ctx := context.Background()
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO audit.events (org_id, actor_type, action, created_at) VALUES
		($1, 'system', 'old.one.done', now() - interval '400 days'), ($1, 'system', 'new.one.done', now())`, orgA); err != nil {
		t.Fatal(err)
	}
	if _, err := m.retain(ctx, time.Now().AddDate(0, 0, -365)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM audit.events WHERE org_id = $1`, orgA).Scan(&n); err != nil || n != 1 {
		t.Errorf("after retention: %d %v", n, err)
	}
}

func TestArchiveDay(t *testing.T) {
	m, _, orgA, orgB := newEnv(t)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	for i := range 1002 { // more than a page
		if _, err := m.deps.Pool.Exec(t.Context(), `INSERT INTO audit.events (org_id, actor_type, action, created_at) VALUES ($1, 'system', $2, $3)`,
			orgA, fmt.Sprintf("a.%04d", i), day.Add(time.Duration(i/3)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	m.Record(t.Context(), kernel.AuditEvent{Action: "b.x", OrgID: orgB})
	since, err := m.ArchiveKinds()[0].Since(t.Context(), orgA)
	if err != nil || !since.Equal(day) {
		t.Fatal(since, err)
	}
	var buf strings.Builder
	n, err := m.ArchiveDay(t.Context(), orgA, "", "log", day, &buf)
	if err != nil || n != 1002 || strings.Count(buf.String(), "\n") != 1002 || strings.Contains(buf.String(), "b.x") {
		t.Fatal(n, err)
	}
	for i := range 1002 {
		if !strings.Contains(buf.String(), fmt.Sprintf(`"a.%04d"`, i)) {
			t.Fatal("missing event", i)
		}
	}
	if n, err := m.ArchiveDay(t.Context(), orgA, "", "log", day.AddDate(0, 0, -1), &buf); n != 0 || err != nil {
		t.Fatal(n, err)
	}
}

// The archive starts with the first day it has something to write for: members' account events since they joined count too.
func TestArchiveSince(t *testing.T) {
	m, _, org, empty := newEnv(t)
	member := uuid()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	m.SetMembers(func(_ context.Context, id string) (map[string]time.Time, error) {
		if id != org {
			return nil, nil
		}
		return map[string]time.Time{member: today.AddDate(0, 0, -5)}, nil
	})
	since := func(id string) time.Time {
		t.Helper()
		s, err := m.ArchiveKinds()[0].Since(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	add := func(orgID any, action string, at time.Time) {
		t.Helper()
		if _, err := m.deps.Pool.Exec(t.Context(), `INSERT INTO audit.events (org_id, actor_type, actor_id, action, created_at) VALUES ($1, 'user', $2, $3, $4)`,
			orgID, member, action, at); err != nil {
			t.Fatal(err)
		}
	}
	add(nil, "auth.user.signed_in", today.AddDate(0, 0, -9)) // before joining: not the org's business
	if s := since(org); !s.IsZero() {
		t.Errorf("nothing visible: %v", s)
	}
	add(nil, "auth.user.signed_in", today.AddDate(0, 0, -2))
	if s := since(org); !s.Equal(today.AddDate(0, 0, -2)) {
		t.Errorf("account events only: %v", s)
	}
	add(org, "archive.target.saved", today)
	if s := since(org); !s.Equal(today.AddDate(0, 0, -2)) {
		t.Errorf("with an event of the org: %v", s)
	}
	if s := since(empty); !s.IsZero() {
		t.Errorf("other organization: %v", s)
	}
}

// lineHook calls after when n lines were written.
type lineHook struct {
	n     int
	after func()
}

func (l *lineHook) Write(p []byte) (int, error) {
	if l.n--; l.n == 0 {
		l.after()
	}
	return len(p), nil
}

// An event that vanishes at the end of a page must not pass for the end of the day.
func TestArchiveDayCursorGone(t *testing.T) {
	m, _, org, _ := newEnv(t)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	if _, err := m.deps.Pool.Exec(t.Context(), `INSERT INTO audit.events (org_id, actor_type, action, created_at)
		SELECT $1, 'system', 'c.' || i, $2::timestamptz + i * interval '1 millisecond' FROM generate_series(1, 1500) i`, org, day); err != nil {
		t.Fatal(err)
	}
	w := &lineHook{n: 1000, after: func() {
		if _, err := m.deps.Pool.Exec(t.Context(), `DELETE FROM audit.events WHERE org_id = $1 AND action = 'c.1000'`, org); err != nil {
			t.Error(err)
		}
	}}
	if n, err := m.ArchiveDay(t.Context(), org, "", "log", day, w); err == nil {
		t.Fatal("a cut file passed for a whole one:", n)
	}
}
