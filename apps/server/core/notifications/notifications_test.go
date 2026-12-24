// SPDX-License-Identifier: AGPL-3.0-only

package notifications

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// testAuth: X-Test-User signs in as that user; X-Test-Token makes it an API token.
type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	p := kernel.Principal{Kind: kernel.PrincipalUser, UserID: id, SessionID: r.Header.Get("X-Test-Session")}
	if r.Header.Get("X-Test-Token") != "" {
		p.TokenID, p.Scopes = "t1", []string{"*"}
	}
	return p, nil
}

// product is a module whose view permission members (not viewers) hold.
type product struct{}

func (product) Info() kernel.Info             { return kernel.Info{ID: "demo", Label: "Demo"} }
func (product) Migrations() fs.FS             { return nil }
func (product) Register(*kernel.Router) error { return nil }
func (product) Permissions() []kernel.Permission {
	return []kernel.Permission{{Key: "demo.overview.view", Label: "See demo", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember}}
}

type env struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
	ten  *tenancy.Module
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
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: nopAudit{}, Mail: kernel.NopMailer{}}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	m := New(deps)
	m.SetCore(au, ten)
	if err := p.Add(au, ten, m, product{}); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, pool: pool, ten: ten, m: m}
}

type nopAudit struct{}

func (nopAudit) Record(context.Context, kernel.AuditEvent) {}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *env) user(name string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, $2) RETURNING id::text`,
		uniq()+"@example.com", name).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) req(method, path, user string, body any, code int, token bool) []byte {
	e.t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("X-Requested-With", "pulseward")
	r.Header.Set("X-Test-User", user)
	if token {
		r.Header.Set("X-Test-Token", "1")
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != code {
		e.t.Fatalf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, code)
	}
	return rec.Body.Bytes()
}

func (e *env) want(method, path, user string, body any, code int) []byte {
	e.t.Helper()
	return e.req(method, path, user, body, code, false)
}

func (e *env) org(owner string) kernel.Org {
	e.t.Helper()
	slug := "t-" + uniq()
	e.want("POST", "/api/v1/orgs", owner, map[string]string{"name": "Org " + slug, "slug": slug}, 201)
	o, err := e.ten.Org(context.Background(), slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return o
}

func (e *env) project(o kernel.Org, owner, slug string) kernel.Project {
	e.t.Helper()
	e.want("POST", "/api/v1/orgs/"+o.Slug+"/projects", owner, map[string]string{"name": strings.ToUpper(slug), "slug": slug}, 201)
	p, err := e.ten.Project(context.Background(), o, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) member(o kernel.Org, id string, role kernel.Role) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, $3)`, o.ID, id, role); err != nil {
		e.t.Fatal(err)
	}
}

type page struct {
	Items      []item
	NextCursor *string
	Unread     int
}

func (e *env) list(user, query string) page {
	e.t.Helper()
	var p page
	if err := json.Unmarshal(e.want("GET", "/api/v1/notifications"+query, user, nil, 200), &p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) unread(user string) int {
	e.t.Helper()
	var r struct{ Count int }
	_ = json.Unmarshal(e.want("GET", "/api/v1/notifications/unread", user, nil, 200), &r)
	return r.Count
}

func note(p kernel.Project, title string) kernel.Notification {
	return kernel.Notification{Source: "demo", Event: "thing.assigned", Severity: kernel.SeverityInfo, Title: title,
		URL: "https://pw.example/acme/demo/things/1?project=" + p.Slug, Project: &p}
}

func TestInbox(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner, alice, viewer, stranger := e.user("Owner"), e.user("Alice Doe"), e.user("Viewer"), e.user("Stranger")
	o := e.org(owner)
	web, api := e.project(o, owner, "web"), e.project(o, owner, "api")
	e.member(o, alice, kernel.RoleMember)
	e.member(o, viewer, kernel.RoleViewer)

	// The actor (principal in ctx), members without the view permission and non-members get nothing.
	actx := kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: owner})
	if err := e.m.NotifyUsers(actx, &o, []string{owner, alice, alice, viewer, stranger, "nope"}, kernel.CategoryAssigned, note(web, "Assigned to you")); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{owner, viewer, stranger} {
		if n := e.unread(u); n != 0 {
			t.Errorf("unread of a non-recipient: %d", n)
		}
	}
	p := e.list(alice, "")
	if len(p.Items) != 1 || p.Unread != 1 || e.unread(alice) != 1 {
		t.Fatalf("alice: %+v", p)
	}
	it := p.Items[0]
	if it.Path != "/acme/demo/things/1?project=web" || it.Project == nil || it.Project.Slug != "web" || it.Org == nil || it.Org.Slug != o.Slug || it.Read {
		t.Errorf("item %+v", it)
	}

	// Errors: unknown category, a project of another org, no project.
	if err := e.m.NotifyUsers(ctx, &o, []string{alice}, "nope", note(web, "x")); err == nil {
		t.Error("unknown category accepted")
	}
	other := e.org(owner)
	op := e.project(other, owner, "web")
	if err := e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryAssigned, note(op, "x")); err == nil {
		t.Error("foreign project accepted")
	}

	// A repeat of an unread item with the same dedup key bumps it.
	n := note(api, "Comment")
	n.DedupKey = "issue-1"
	for range 3 {
		if err := e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryComments, n); err != nil {
			t.Fatal(err)
		}
	}
	p = e.list(alice, "")
	if len(p.Items) != 2 || p.Items[0].Count != 3 || p.Items[0].Title != "Comment" {
		t.Fatalf("bundled: %+v", p.Items)
	}

	// Account notifications go to the user even as the actor, and need no org.
	if err := e.m.NotifyUsers(kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: alice}), nil,
		[]string{alice}, kernel.CategoryAccount, kernel.Notification{Source: "auth", Event: "account.security", Title: "Password changed", URL: "/account/security"}); err != nil {
		t.Fatal(err)
	}
	if p = e.list(alice, ""); len(p.Items) != 3 || p.Items[0].Org != nil || p.Items[0].Path != "/account/security" {
		t.Fatalf("account item: %+v", p.Items[0])
	}

	// Paging.
	p1 := e.list(alice, "?limit=2")
	if len(p1.Items) != 2 || p1.NextCursor == nil {
		t.Fatalf("page 1: %+v", p1)
	}
	p2 := e.list(alice, "?limit=2&before="+*p1.NextCursor)
	if len(p2.Items) != 1 || p2.NextCursor != nil || p2.Items[0].ID == p1.Items[1].ID {
		t.Fatalf("page 2: %+v", p2)
	}
	e.want("GET", "/api/v1/notifications?before=x", alice, nil, 422)
	e.want("GET", "/api/v1/notifications?limit=500", alice, nil, 422)

	// Reading: another user's IDs change nothing; then one, then all.
	var res struct{ Updated int }
	_ = json.Unmarshal(e.want("POST", "/api/v1/notifications/read", owner, map[string]any{"ids": []string{it.ID}}, 200), &res)
	if res.Updated != 0 {
		t.Errorf("marked another user's item: %d", res.Updated)
	}
	e.want("POST", "/api/v1/notifications/read", alice, map[string]any{}, 422)
	e.want("POST", "/api/v1/notifications/read", alice, map[string]any{"ids": []string{"x"}}, 422)
	e.want("POST", "/api/v1/notifications/read", alice, map[string]any{"ids": []string{it.ID}}, 200)
	if e.unread(alice) != 2 || len(e.list(alice, "?unread=1").Items) != 2 {
		t.Errorf("after one read: %d", e.unread(alice))
	}
	e.want("POST", "/api/v1/notifications/read", alice, map[string]any{"all": true}, 200)
	if e.unread(alice) != 0 {
		t.Error("all read")
	}

	// API tokens never read the inbox.
	e.req("GET", "/api/v1/notifications", alice, nil, 403, true)
	e.req("GET", "/api/v1/notifications/unread", alice, nil, 403, true)
	e.req("PUT", "/api/v1/notifications/preferences", alice, map[string]any{"categories": map[string]bool{"assigned": false}}, 403, true)
}

// TestInboxVisibility: items of a project the user can no longer see, and of an org they left, are hidden.
func TestInboxVisibility(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner, bob := e.user("Owner"), e.user("Bob")
	o := e.org(owner)
	web, api := e.project(o, owner, "web"), e.project(o, owner, "api")
	// Bob is a viewer with the view permission granted for web only.
	e.member(o, bob, kernel.RoleViewer)
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.grants (org_id, user_id, permission, project_id) VALUES ($1, $2, 'demo.overview.view', $3)`, o.ID, bob, web.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []kernel.Project{web, api} {
		if err := e.m.NotifyUsers(ctx, &o, []string{bob}, kernel.CategoryAssigned, note(p, p.Slug)); err != nil {
			t.Fatal(err)
		}
	}
	if p := e.list(bob, ""); len(p.Items) != 1 || p.Items[0].Title != "web" {
		t.Fatalf("send-time check: %+v", p.Items)
	}
	// An item of api (as if Bob lost access after it was sent) stays hidden, also from the count.
	if _, err := e.pool.Exec(ctx, `INSERT INTO notifications.items (user_id, org_id, project_id, source, event, category, severity, title)
		VALUES ($1, $2, $3, 'demo', 'x', 'assigned', 'info', 'hidden')`, bob, o.ID, api.ID); err != nil {
		t.Fatal(err)
	}
	if p := e.list(bob, ""); len(p.Items) != 1 || p.Unread != 1 || e.unread(bob) != 1 {
		t.Fatalf("hidden project: %+v", p)
	}
	// Marking all read leaves (and does not count) the hidden item.
	var res struct{ Updated int }
	_ = json.Unmarshal(e.want("POST", "/api/v1/notifications/read", bob, map[string]any{"all": true}, 200), &res)
	var hiddenUnread bool
	_ = e.pool.QueryRow(ctx, `SELECT read_at IS NULL FROM notifications.items WHERE user_id = $1 AND title = 'hidden'`, bob).Scan(&hiddenUnread)
	if res.Updated != 1 || !hiddenUnread {
		t.Errorf("read all touched a hidden item: updated %d, hidden unread %v", res.Updated, hiddenUnread)
	}
	// Leaving the org hides the rest.
	if _, err := e.pool.Exec(ctx, `DELETE FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2`, o.ID, bob); err != nil {
		t.Fatal(err)
	}
	if p := e.list(bob, ""); len(p.Items) != 0 || e.unread(bob) != 0 {
		t.Fatalf("after leaving: %+v", p)
	}
	// The org requiring 2FA hides its items from a session without it.
	carol := e.user("Carol")
	e.member(o, carol, kernel.RoleMember)
	_ = e.m.NotifyUsers(ctx, &o, []string{carol}, kernel.CategoryAssigned, note(web, "web"))
	if _, err := e.pool.Exec(ctx, `UPDATE tenancy.organizations SET require_two_factor = true WHERE id = $1`, o.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.unread(carol); n != 0 {
		t.Errorf("2FA org without 2FA: %d", n)
	}
}

func TestPreferences(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner, alice := e.user("Owner"), e.user("Alice")
	o := e.org(owner)
	web := e.project(o, owner, "web")
	e.member(o, alice, kernel.RoleMember)

	var r struct{ Categories []preference }
	_ = json.Unmarshal(e.want("GET", "/api/v1/notifications/preferences", alice, nil, 200), &r)
	if len(r.Categories) != len(categories) || !r.Categories[0].Enabled {
		t.Fatalf("defaults: %+v", r)
	}
	var bad struct {
		Error struct{ Fields map[string]string }
	}
	_ = json.Unmarshal(e.want("PUT", "/api/v1/notifications/preferences", alice, map[string]any{"categories": map[string]bool{"nope": true}}, 422), &bad)
	if bad.Error.Fields["categories.nope"] == "" {
		t.Errorf("fields %v", bad.Error.Fields)
	}
	_ = json.Unmarshal(e.want("PUT", "/api/v1/notifications/preferences", alice, map[string]any{"categories": map[string]bool{"assigned": false}}, 200), &r)
	if r.Categories[0].Key != "assigned" || r.Categories[0].Enabled {
		t.Fatalf("saved: %+v", r)
	}
	_ = e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryAssigned, note(web, "off"))
	_ = e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryMentions, note(web, "on"))
	if p := e.list(alice, ""); len(p.Items) != 1 || p.Items[0].Title != "on" {
		t.Fatalf("category off: %+v", p.Items)
	}

	// The hourly cap drops further items, but never account security items.
	for i := range hourlyCap + 5 {
		n := note(web, "spam")
		n.DedupKey = strings.Repeat("k", i+1)
		_ = e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryMentions, n)
	}
	_ = e.m.NotifyUsers(ctx, nil, []string{alice}, kernel.CategoryAccount, kernel.Notification{Source: "auth", Event: "account.security", Title: "pw"})
	if p := e.list(alice, ""); p.Unread != hourlyCap+1 || p.Items[0].Title != "pw" {
		t.Fatalf("cap: unread %d, newest %q", p.Unread, p.Items[0].Title)
	}

	// Retention: old items go.
	if _, err := e.pool.Exec(ctx, `UPDATE notifications.items SET updated_at = now() - interval '91 days' WHERE user_id = $1`, alice); err != nil {
		t.Fatal(err)
	}
	if err := e.m.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if e.unread(alice) != 0 {
		t.Error("retention")
	}
}

func TestMentions(t *testing.T) {
	if got := handles("hi @Alice, @bob.smith. and @alice again; mail a@b.c and @-x"); !slices.Equal(got, []string{"alice", "bob.smith"}) {
		t.Errorf("handles %q", got)
	}
	e := setup(t)
	ctx := context.Background()
	owner := e.user("Owner")
	o := e.org(owner)
	alice, al2, bob := e.user("Alice Doe"), e.user("Alice Roe"), e.user("Bob Smith")
	for _, u := range []string{alice, al2, bob} {
		e.member(o, u, kernel.RoleMember)
	}
	outsider := e.user("Zed Unique")
	var bobMail string
	_ = e.pool.QueryRow(ctx, `SELECT split_part(email, '@', 1) FROM auth.users WHERE id = $1`, bob).Scan(&bobMail)
	// "alice" is ambiguous (two first names), full names and email local parts are not; non-members never match.
	got, err := e.m.Mentioned(ctx, o, "@alice @AliceDoe @"+bobMail+" @zedunique")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{alice, bob}) {
		t.Errorf("mentioned %v, want alice and bob (not %s)", got, outsider)
	}
}

// TestActor: items show who caused them while that person is a member; after leaving the org or
// being deleted they become a former member without name; account items and system sends have none.
func TestActor(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner, anna, ben, bob := e.user("Owner"), e.user("Anna Lee"), e.user("Ben"), e.user("Bob")
	o := e.org(owner)
	web := e.project(o, owner, "web")
	for _, u := range []string{anna, ben, bob} {
		e.member(o, u, kernel.RoleMember)
	}
	as := func(u string) context.Context {
		return kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: u})
	}
	for _, s := range []struct{ by, title string }{{anna, "by anna"}, {ben, "by ben"}, {"", "by system"}} {
		c := ctx
		if s.by != "" {
			c = as(s.by)
		}
		if err := e.m.NotifyUsers(c, &o, []string{bob}, kernel.CategoryAssigned, note(web, s.title)); err != nil {
			t.Fatal(err)
		}
	}
	_ = e.m.NotifyUsers(as(anna), nil, []string{bob}, kernel.CategoryAccount, kernel.Notification{Source: "auth", Event: "account.security", Title: "account"})
	actors := func() map[string]*kernel.Person {
		out := map[string]*kernel.Person{}
		for _, it := range e.list(bob, "").Items {
			out[it.Title] = it.Actor
		}
		return out
	}
	a := actors()
	if p := a["by anna"]; p == nil || p.ID != anna || p.Name != "Anna Lee" || p.Former {
		t.Fatalf("anna: %+v", p)
	}
	if a["by system"] != nil || a["account"] != nil {
		t.Fatalf("no actor expected: %+v %+v", a["by system"], a["account"])
	}
	// Anna leaves the org, Ben's account is deleted: both stay as former members, without names.
	if _, err := e.pool.Exec(ctx, `DELETE FROM tenancy.memberships WHERE org_id = $1 AND user_id = $2`, o.ID, anna); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM auth.users WHERE id = $1`, ben); err != nil {
		t.Fatal(err)
	}
	a = actors()
	for _, k := range []string{"by anna", "by ben"} {
		if p := a[k]; p == nil || !p.Former || p.Name != "" || p.AvatarURL != "" {
			t.Errorf("%s: %+v", k, p)
		}
	}
	// The JSON never carries an email.
	if b := e.want("GET", "/api/v1/notifications", bob, nil, 200); strings.Contains(string(b), "@example.com") {
		t.Errorf("email in list: %s", b)
	}
}
