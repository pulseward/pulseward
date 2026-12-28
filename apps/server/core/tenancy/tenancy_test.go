// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// fakeAuth signs requests in as the user in X-Test-User; X-Test-2FA: 1 marks 2FA as passed;
// X-Test-Method is the session's sign-in method.
type fakeAuth struct{}

func (fakeAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	p := kernel.Principal{Kind: kernel.PrincipalUser, UserID: id, TwoFactor: r.Header.Get("X-Test-2FA") == "1",
		Method: r.Header.Get("X-Test-Method")}
	// X-Test-Token: "<scope>,<scope>|<org ID>" makes it an API token request.
	if t := r.Header.Get("X-Test-Token"); t != "" {
		scopes, org, _ := strings.Cut(t, "|")
		p.TokenID, p.Scopes, p.TokenOrg = "tok", strings.Split(scopes, ","), org
	}
	return p, nil
}

type recorder struct {
	mu     sync.Mutex
	events []kernel.AuditEvent
}

func (r *recorder) Record(_ context.Context, e kernel.AuditEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) find(action, targetID string) *kernel.AuditEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i].Action == action && (targetID == "" || r.events[i].TargetID == targetID) {
			return &r.events[i]
		}
	}
	return nil
}

// demo is a product module whose permissions cover every MinRole and scope.
type demo struct{}

func (demo) Info() kernel.Info             { return kernel.Info{ID: "demo", Label: "Demo"} }
func (demo) Migrations() fs.FS             { return nil }
func (demo) Register(*kernel.Router) error { return nil }
func (demo) Permissions() []kernel.Permission {
	return []kernel.Permission{
		{Key: "demo.items.view", Label: "View items", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "demo.items.edit", Label: "Edit items", Scope: kernel.ScopeProject, MinRole: kernel.RoleMember, Requires: []string{"demo.items.view"}},
		{Key: "demo.settings.manage", Label: "Manage settings", Scope: kernel.ScopeOrg, MinRole: kernel.RoleAdmin},
		{Key: "demo.secret.read", Label: "Read secrets", Scope: kernel.ScopeProject, Sensitive: "secrets"},
	}
}

type env struct {
	t    *testing.T
	h    http.Handler
	ten  *Module
	pool *pgxpool.Pool
	aud  *recorder
	mail *recMail
}

// recMail records queued mail; enabled toggles kernel.Mailer.Enabled.
type recMail struct {
	mu      sync.Mutex
	enabled bool
	sent    []kernel.Mail
}

func (f *recMail) Enabled() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.enabled }
func (f *recMail) Send(_ context.Context, m kernel.Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return nil
}

func setup(t *testing.T) *env {
	t.Helper()
	url := dbtest.URL(t)
	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	aud := &recorder{}
	ml := &recMail{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: aud, Mail: ml}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(fakeAuth{}, ten, ten)
	if err := p.Add(au, ten, demo{}); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, ten: ten, pool: pool, aud: aud, mail: ml}
}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

// user inserts a user (the auth module is a stub) and returns its ID.
func (e *env) user(email string) string {
	e.t.Helper()
	if email == "" {
		email = uniq() + "@example.com"
	}
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, $2) RETURNING id::text`,
		email, "User "+email).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

type resp struct {
	code int
	body map[string]any
	raw  string
}

// do sends a request as user ("" = signed out; a "+2fa" suffix marks 2FA as passed) with an optional JSON body.
func (e *env) do(method, path, user string, body ...any) resp {
	e.t.Helper()
	rd := bytes.NewReader(nil)
	if len(body) > 0 && body[0] != nil {
		b, _ := json.Marshal(body[0])
		rd = bytes.NewReader(b)
	}
	user, twoFactor := strings.CutSuffix(user, "+2fa")
	user, signIn, _ := strings.Cut(user, "#") // "<id>#oauth:google": the session's sign-in method
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("X-Requested-With", "pulseward")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if twoFactor {
		req.Header.Set("X-Test-2FA", "1")
	}
	if signIn != "" {
		req.Header.Set("X-Test-Method", signIn)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := resp{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func (e *env) want(r resp, code int) resp {
	e.t.Helper()
	if r.code != code {
		e.t.Fatalf("got %d %s, want %d", r.code, r.raw, code)
	}
	return r
}

// org creates an org owned by owner (with one project "web") and returns its slug and ID.
func (e *env) org(owner string) (slug, id string) {
	e.t.Helper()
	slug = "t-" + uniq()
	r := e.want(e.do("POST", "/api/v1/orgs", owner, map[string]string{"name": "Org " + slug, "slug": slug}), 201)
	id = r.body["org"].(map[string]any)["id"].(string)
	e.want(e.do("POST", "/api/v1/orgs/"+slug+"/projects", owner, map[string]string{"name": "Web", "slug": "web"}), 201)
	return slug, id
}

func (e *env) addMember(orgID, userID string, role kernel.Role) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, $3)`,
		orgID, userID, role); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) project(orgSlug, slug string) kernel.Project {
	e.t.Helper()
	o, err := e.ten.Org(context.Background(), orgSlug)
	if err != nil {
		e.t.Fatal(err)
	}
	p, err := e.ten.Project(context.Background(), o, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func userP(id string) kernel.Principal {
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}
}

func TestCanMatrix(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	e.want(e.do("POST", "/api/v1/orgs/"+slug+"/projects", owner, map[string]string{"name": "API", "slug": "api"}), 201)
	org := kernel.Org{ID: orgID, Slug: slug}
	web, api := e.project(slug, "web"), e.project(slug, "api")

	users := map[kernel.Role]string{kernel.RoleOwner: owner}
	for _, role := range []kernel.Role{kernel.RoleViewer, kernel.RoleMember, kernel.RoleAdmin} {
		users[role] = e.user("")
		e.addMember(orgID, users[role], role)
	}
	minRoles := map[string]kernel.Role{"demo.items.view": kernel.RoleViewer, "demo.items.edit": kernel.RoleMember,
		"demo.settings.manage": kernel.RoleAdmin, "demo.secret.read": ""}
	for role, uid := range users {
		for perm, min := range minRoles {
			want := role == kernel.RoleOwner || (min != "" && role.Rank() >= min.Rank())
			for _, proj := range []*kernel.Project{nil, &web} {
				got, err := e.ten.Can(ctx, userP(uid), perm, org, proj)
				if err != nil || got != want {
					t.Errorf("%s %s project=%v: got %v %v, want %v", role, perm, proj != nil, got, err, want)
				}
			}
		}
		if ok, _ := e.ten.Can(ctx, userP(uid), "demo.unknown.view", org, nil); ok {
			t.Errorf("%s: unknown permission allowed", role)
		}
	}

	viewer := users[kernel.RoleViewer]
	// Org-wide grant.
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.grants (org_id, user_id, permission) VALUES ($1, $2, 'demo.settings.manage')`, orgID, viewer); err != nil {
		t.Fatal(err)
	}
	// Project grant in web only.
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.grants (org_id, user_id, permission, project_id) VALUES ($1, $2, 'demo.secret.read', $3)`, orgID, viewer, web.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		perm string
		proj *kernel.Project
		want bool
	}{
		{"demo.settings.manage", nil, true},
		{"demo.secret.read", &web, true},
		{"demo.secret.read", &api, false},
		{"demo.secret.read", nil, false}, // a project grant never satisfies an org-wide check
	} {
		if got, err := e.ten.Can(ctx, userP(viewer), c.perm, org, c.proj); err != nil || got != c.want {
			t.Errorf("viewer grant %s project=%v: got %v %v, want %v", c.perm, c.proj != nil, got, err, c.want)
		}
	}

	// ProjectsWith: by role all projects, by a project grant only that project, none without access.
	slugs := func(uid, perm string) []string {
		ps, err := e.ten.ProjectsWith(ctx, userP(uid), perm, org)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.Slug)
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		uid, perm string
		want      []string
	}{
		{viewer, "demo.items.view", []string{"api", "web"}},
		{viewer, "demo.secret.read", []string{"web"}},
		{users[kernel.RoleMember], "demo.secret.read", nil},
		{owner, "demo.secret.read", []string{"api", "web"}},
		{viewer, "demo.unknown.view", nil},
	} {
		if got := slugs(c.uid, c.perm); !slices.Equal(got, c.want) {
			t.Errorf("ProjectsWith %s: got %v, want %v", c.perm, got, c.want)
		}
	}

	outsider := e.user("")
	if _, err := e.pool.Exec(ctx, `UPDATE auth.users SET instance_admin = true WHERE id = $1`, outsider); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]kernel.Principal{
		"non-member":     userP(outsider),
		"instance admin": {Kind: kernel.PrincipalUser, UserID: outsider, InstanceAdmin: true},
		"api key":        {Kind: kernel.PrincipalKey, KeyID: "k"},
		"empty":          {},
	} {
		if got, err := e.ten.Can(ctx, p, "demo.items.view", org, &web); got || err != nil {
			t.Errorf("%s: got %v %v, want false", name, got, err)
		}
	}
	// A project of another org never matches.
	otherSlug, _ := e.org(e.user(""))
	other := e.project(otherSlug, "web")
	if got, _ := e.ten.Can(ctx, userP(owner), "demo.items.view", org, &other); got {
		t.Error("project of another org accepted")
	}

	// 2FA requirement.
	if _, err := e.pool.Exec(ctx, `UPDATE tenancy.organizations SET require_two_factor = true WHERE id = $1`, orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ten.Can(ctx, userP(viewer), "demo.items.view", org, &web); !errors.Is(err, kernel.ErrTwoFactorRequired) {
		t.Errorf("member without 2FA: err %v, want ErrTwoFactorRequired", err)
	}
	if got, err := e.ten.Can(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: viewer, TwoFactor: true}, "demo.items.view", org, &web); !got || err != nil {
		t.Errorf("member with 2FA: got %v %v", got, err)
	}
	if got, err := e.ten.Can(ctx, userP(outsider), "demo.items.view", org, &web); got || err != nil {
		t.Errorf("non-member in 2FA org: got %v %v, want false nil", got, err)
	}
	r := e.do("GET", "/api/v1/orgs/"+slug, viewer)
	if r.code != 403 || !strings.Contains(r.raw, "two_factor_required") {
		t.Errorf("HTTP without 2FA: %d %s", r.code, r.raw)
	}
	e.want(e.do("GET", "/api/v1/orgs/"+slug, viewer+"+2fa"), 200)
}

// Can and ProjectsWith are two implementations of one rule: they must agree for every project.
func TestCanMatchesProjectsWith(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	exec := func(sql string, a ...any) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatal(err)
		}
	}
	owner := e.user("")
	slug, orgID := e.org(owner)
	e.want(e.do("POST", "/api/v1/orgs/"+slug+"/projects", owner, map[string]string{"name": "API", "slug": "api"}), 201)
	org := kernel.Org{ID: orgID, Slug: slug}
	otherSlug, otherID := e.org(owner)
	projects := []kernel.Project{e.project(slug, "web"), e.project(slug, "api"), e.project(otherSlug, "web")}
	perms := []string{"demo.items.view", "demo.items.edit", "demo.secret.read", "demo.unknown.view"}

	users := map[string]string{"owner": owner, "outsider": e.user("")}
	for _, role := range []kernel.Role{kernel.RoleViewer, kernel.RoleMember, kernel.RoleAdmin} {
		users[string(role)] = e.user("")
		e.addMember(orgID, users[string(role)], role)
	}
	for _, name := range []string{"project grant", "org grant", "grant elsewhere"} {
		users[name] = e.user("")
		e.addMember(orgID, users[name], kernel.RoleViewer)
	}
	e.addMember(otherID, users["grant elsewhere"], kernel.RoleViewer)
	const grant = `INSERT INTO tenancy.grants (org_id, user_id, permission, project_id) VALUES ($1, $2, 'demo.secret.read', $3)`
	exec(grant, orgID, users["project grant"], projects[0].ID)
	exec(grant, orgID, users["org grant"], nil)
	exec(grant, otherID, users["grant elsewhere"], nil)

	sessions := map[string]kernel.Principal{
		"password":         {Method: "password"},
		"password and 2FA": {Method: "password", TwoFactor: true},
		"google and 2FA":   {Method: "oauth:google", TwoFactor: true},
		"passkey":          {Method: "passkey", TwoFactor: true},
		"read token":       {Method: "password", TwoFactor: true, TokenID: "t", Scopes: []string{"*.*.view"}},
		"secret token":     {Method: "password", TwoFactor: true, TokenID: "t", Scopes: []string{"demo.secret.read"}, TokenOrg: orgID},
		"foreign token":    {Method: "password", TwoFactor: true, TokenID: "t", Scopes: []string{"*"}, TokenOrg: otherID},
		"ingest key":       {Kind: kernel.PrincipalKey},
	}
	allowed, refused := 0, 0
	for _, policy := range []struct {
		twoFactor bool
		signIn    []string
	}{{false, []string{}}, {true, []string{}}, {false, []string{"google"}}, {false, []string{"passkey"}}} {
		exec(`UPDATE tenancy.organizations SET require_two_factor = $2, allowed_sign_in = $3 WHERE id = $1`, orgID, policy.twoFactor, policy.signIn)
		for user, uid := range users {
			for session, p := range sessions {
				p.UserID = uid
				if p.Kind == "" {
					p.Kind = kernel.PrincipalUser
				}
				for _, perm := range perms {
					list, listErr := e.ten.ProjectsWith(ctx, p, perm, org)
					for _, proj := range projects {
						ok, err := e.ten.Can(ctx, p, perm, org, &proj)
						in := slices.ContainsFunc(list, func(x kernel.Project) bool { return x.ID == proj.ID })
						// Can refuses a project of another org before it looks at the policy.
						if ok != in || (proj.OrgID == orgID && !errors.Is(err, listErr)) {
							t.Errorf("%+v, %s, %s, %s, %s/%s: Can = %v %v, ProjectsWith lists it = %v %v", policy, user, session, perm, proj.OrgID, proj.Slug, ok, err, in, listErr)
						}
						if ok {
							allowed++
						} else if err != nil {
							refused++
						}
					}
				}
			}
		}
	}
	if allowed == 0 || refused == 0 {
		t.Fatalf("the matrix covers nothing: %d allowed, %d refused by policy", allowed, refused)
	}
}

func TestPasskeySignInPolicy(t *testing.T) {
	e := setup(t)
	owner, member := e.user(""), e.user("")
	slug, orgID := e.org(owner)
	e.addMember(orgID, member, kernel.RoleMember)
	org := kernel.Org{ID: orgID, Slug: slug}
	passkey := kernel.Principal{Kind: kernel.PrincipalUser, UserID: member, Method: "passkey", TwoFactor: true}
	password := passkey
	password.Method = "password"
	for _, c := range []struct {
		p         kernel.Principal
		twoFactor bool
		signIn    []string
		want      error
	}{
		{passkey, true, []string{"passkey"}, nil},
		{passkey, false, []string{"password"}, kernel.ErrSignInMethod},
		{passkey, false, []string{"google"}, kernel.ErrSignInMethod},
		{password, false, []string{"passkey"}, kernel.ErrSignInMethod},
	} {
		if _, err := e.pool.Exec(context.Background(), `UPDATE tenancy.organizations SET require_two_factor = $2, allowed_sign_in = $3 WHERE id = $1`, orgID, c.twoFactor, c.signIn); err != nil {
			t.Fatal(err)
		}
		ok, err := e.ten.Can(context.Background(), c.p, "demo.items.view", org, nil)
		if ok != (c.want == nil) || !errors.Is(err, c.want) {
			t.Errorf("%s under 2FA %v, %v: Can = %v %v, want error %v", c.p.Method, c.twoFactor, c.signIn, ok, err, c.want)
		}
	}
}

func TestGrantRules(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin, viewer, member := e.user(""), e.user(""), e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	e.addMember(orgID, viewer, kernel.RoleViewer)
	e.addMember(orgID, member, kernel.RoleMember)
	grants := "/api/v1/orgs/" + slug + "/grants"

	// Requires expansion: edit brings view along.
	r := e.want(e.do("POST", grants, admin, map[string]string{"userId": viewer, "permission": "demo.items.edit", "project": "web"}), 201)
	got := map[string]bool{}
	for _, g := range r.body["grants"].([]any) {
		g := g.(map[string]any)
		got[g["permission"].(string)] = true
		if g["project"].(map[string]any)["slug"] != "web" {
			t.Errorf("grant not scoped to web: %v", g)
		}
	}
	if !got["demo.items.edit"] || !got["demo.items.view"] || len(got) != 2 {
		t.Errorf("expanded grants = %v", got)
	}
	if ev := e.aud.find("tenancy.grant.added", viewer); ev == nil || ev.Meta["project"] != "web" || ev.ProjectID == "" {
		t.Errorf("audit grant.added = %+v", ev)
	}
	// Granting again adds nothing.
	r = e.want(e.do("POST", grants, admin, map[string]string{"userId": viewer, "permission": "demo.items.edit", "project": "web"}), 201)
	if n := len(r.body["grants"].([]any)); n != 0 {
		t.Errorf("duplicate grant added %d rows", n)
	}
	// Access endpoint reflects the project grant only inside the project.
	acc := e.want(e.do("GET", "/api/v1/orgs/"+slug+"/access?project=web", viewer), 200)
	if !strings.Contains(acc.raw, `"demo.items.edit"`) {
		t.Errorf("project access misses grant: %s", acc.raw)
	}
	acc = e.want(e.do("GET", "/api/v1/orgs/"+slug+"/access", viewer), 200)
	if slices.Contains(acc.body["permissions"].([]any), any("demo.items.edit")) || acc.body["role"] != "viewer" {
		t.Errorf("org access shows project grant: %s", acc.raw)
	}
	// ...but lists it under the project, for org-wide product views.
	if web := acc.body["projects"].(map[string]any)["web"].([]any); !slices.Contains(web, any("demo.items.edit")) || slices.Contains(web, any("tenancy.org.view")) {
		t.Errorf("org access projects = %s", acc.raw)
	}
	// ScopeOrg permissions cannot be granted per project.
	e.want(e.do("POST", grants, admin, map[string]string{"userId": viewer, "permission": "demo.settings.manage", "project": "web"}), 422)
	// Unknown permission, unknown project, non-member.
	e.want(e.do("POST", grants, admin, map[string]string{"userId": viewer, "permission": "demo.nope.view"}), 422)
	e.want(e.do("POST", grants, admin, map[string]string{"userId": viewer, "permission": "demo.items.view", "project": "nope"}), 422)
	e.want(e.do("POST", grants, admin, map[string]string{"userId": e.user(""), "permission": "demo.items.view"}), 422)
	// Escalation: an admin does not hold the owner-only permission, so cannot grant it.
	e.want(e.do("POST", grants, admin, map[string]string{"userId": viewer, "permission": "demo.secret.read"}), 403)
	// The owner can.
	e.want(e.do("POST", grants, owner, map[string]string{"userId": viewer, "permission": "demo.secret.read"}), 201)
	// A member holding members.manage by grant still cannot pass on what they lack.
	e.want(e.do("POST", grants, owner, map[string]string{"userId": member, "permission": "tenancy.members.manage"}), 201)
	e.want(e.do("POST", grants, member, map[string]string{"userId": viewer, "permission": "demo.settings.manage"}), 403)
	e.want(e.do("POST", grants, member, map[string]string{"userId": viewer, "permission": "demo.items.edit"}), 201)
	// ...nor promote themselves (escalation through roles).
	e.want(e.do("PATCH", "/api/v1/orgs/"+slug+"/members/"+member, member, map[string]string{"role": "admin"}), 403)

	// Removing: the admin cannot remove the owner-only grant, the owner can.
	r = e.want(e.do("GET", grants+"?user="+viewer, admin), 200)
	var secretID string
	for _, g := range r.body["grants"].([]any) {
		if g := g.(map[string]any); g["permission"] == "demo.secret.read" {
			secretID = g["id"].(string)
		}
	}
	e.want(e.do("DELETE", grants+"/"+secretID, admin), 403)
	e.want(e.do("DELETE", grants+"/"+secretID, owner), 204)
	if ev := e.aud.find("tenancy.grant.removed", viewer); ev == nil || ev.Meta["permission"] != "demo.secret.read" {
		t.Errorf("audit grant.removed = %+v", ev)
	}
	e.want(e.do("DELETE", grants+"/"+secretID, owner), 404)

	// Catalog: grouped by module with labels.
	cat := e.want(e.do("GET", "/api/v1/orgs/"+slug+"/permissions", viewer), 200)
	if !strings.Contains(cat.raw, `"module":"demo","label":"Demo"`) || !strings.Contains(cat.raw, `"label":"Organizations"`) {
		t.Errorf("catalog = %s", cat.raw)
	}
}

func TestRoleRules(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin, viewer := e.user(""), e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	e.addMember(orgID, viewer, kernel.RoleViewer)
	members := "/api/v1/orgs/" + slug + "/members/"

	e.want(e.do("PATCH", members+viewer, admin, map[string]string{"role": "owner"}), 403) // only owners assign owner
	e.want(e.do("PATCH", members+owner, admin, map[string]string{"role": "admin"}), 403)  // nor remove it
	e.want(e.do("DELETE", members+owner, admin), 403)
	e.want(e.do("PATCH", members+viewer, admin, map[string]string{"role": "galaxy"}), 422)
	e.want(e.do("PATCH", members+viewer, admin, map[string]string{"role": "member"}), 200)
	if ev := e.aud.find("tenancy.member.role_changed", viewer); ev == nil || ev.Meta["old"] != kernel.RoleViewer || ev.Meta["new"] != kernel.RoleMember {
		t.Errorf("audit role_changed = %+v", ev)
	}

	// The last owner cannot be demoted, removed or leave.
	e.want(e.do("PATCH", members+owner, owner, map[string]string{"role": "admin"}), 422)
	e.want(e.do("DELETE", members+owner, owner), 422)
	e.want(e.do("DELETE", "/api/v1/orgs/"+slug+"/membership", owner), 422)

	// With a second owner both work.
	e.want(e.do("PATCH", members+admin, owner, map[string]string{"role": "owner"}), 200)
	e.want(e.do("DELETE", "/api/v1/orgs/"+slug+"/membership", owner), 204)
	e.want(e.do("GET", "/api/v1/orgs/"+slug, owner), 404)
	e.want(e.do("PATCH", members+admin, admin, map[string]string{"role": "member"}), 422) // admin is now the last owner

	// Removing a member drops their grants too.
	e.want(e.do("POST", "/api/v1/orgs/"+slug+"/grants", admin, map[string]string{"userId": viewer, "permission": "demo.settings.manage"}), 201)
	e.want(e.do("DELETE", members+viewer, admin), 204)
	var n int
	_ = e.pool.QueryRow(context.Background(), `SELECT count(*) FROM tenancy.grants WHERE org_id = $1`, orgID).Scan(&n)
	if n != 0 {
		t.Errorf("%d grants left after removal", n)
	}
	e.want(e.do("DELETE", members+viewer, admin), 404)

	// Member list is enriched from the directory.
	r := e.want(e.do("GET", "/api/v1/orgs/"+slug+"/members", admin), 200)
	if !strings.Contains(r.raw, `"email":"`) || !strings.Contains(r.raw, `"role":"owner"`) {
		t.Errorf("members = %s", r.raw)
	}
}

func TestOrgsProjectsEnvironments(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	for _, s := range []string{"login", "new", "invite", "settings", "api", "reset-password", "healthz"} {
		r := e.want(e.do("POST", "/api/v1/orgs", owner, map[string]string{"name": "X", "slug": s}), 422)
		if !strings.Contains(r.raw, "reserved") {
			t.Errorf("slug %s: %s", s, r.raw)
		}
	}
	for _, s := range []string{"", "a", "Upper", "under_score", strings.Repeat("a", 41), "sp ace"} {
		e.want(e.do("POST", "/api/v1/orgs", owner, map[string]string{"name": "X", "slug": s}), 422)
	}
	e.want(e.do("POST", "/api/v1/orgs", owner, map[string]string{"name": " ", "slug": "t-" + uniq()}), 422)
	slug, orgID := e.org(owner)
	r := e.want(e.do("POST", "/api/v1/orgs", owner, map[string]string{"name": "Dup", "slug": slug}), 422)
	if !strings.Contains(r.raw, "already taken") {
		t.Errorf("duplicate slug: %s", r.raw)
	}
	if ev := e.aud.find("tenancy.org.created", orgID); ev == nil {
		t.Error("org.created not audited")
	}
	r = e.want(e.do("GET", "/api/v1/orgs", owner), 200)
	if !strings.Contains(r.raw, `"slug":"`+slug+`","name":"Org `+slug+`","role":"owner"`) {
		t.Errorf("orgs = %s", r.raw)
	}
	base := "/api/v1/orgs/" + slug
	// Slugs that are dashboard routes under /:org (settings, product modules) are reserved.
	for _, s := range []string{"settings", "connect", "inbox", "errors", "uptime", "demo", "ip", "user"} {
		if r := e.want(e.do("POST", base+"/projects", owner, map[string]string{"name": "S", "slug": s}), 422); !strings.Contains(r.raw, "reserved") {
			t.Errorf("project slug %s: %s", s, r.raw)
		}
	}
	e.want(e.do("PATCH", base+"/projects/web", owner, map[string]string{"slug": "observe"}), 422)
	e.want(e.do("POST", base+"/projects", owner, map[string]string{"name": "Web again", "slug": "web"}), 422)

	// Default environments.
	r = e.want(e.do("GET", base+"/projects/web/environments", owner), 200)
	var slugs []string
	for _, x := range r.body["environments"].([]any) {
		slugs = append(slugs, x.(map[string]any)["slug"].(string))
	}
	if strings.Join(slugs, ",") != "production,staging,development" {
		t.Errorf("environments = %v", slugs)
	}
	r = e.want(e.do("POST", base+"/projects/web/environments", owner, map[string]string{"name": "QA", "slug": "qa"}), 201)
	envID := r.body["environment"].(map[string]any)["id"].(string)
	e.want(e.do("POST", base+"/projects/web/environments", owner, map[string]string{"name": "QA", "slug": "qa"}), 422)
	e.want(e.do("PATCH", base+"/projects/web/environments/"+envID, owner, map[string]string{"name": "Quality"}), 200)
	e.want(e.do("PATCH", base+"/projects/web/environments/not-a-uuid", owner, map[string]string{"name": "Q"}), 404)
	e.want(e.do("DELETE", base+"/projects/web/environments/"+envID, owner), 204)
	if e.aud.find("tenancy.environment.deleted", envID) == nil {
		t.Error("environment.deleted not audited")
	}

	// Org-wide: environments of all projects merged by slug, or of the ?project filter.
	e.want(e.do("POST", base+"/projects", owner, map[string]string{"name": "Api", "slug": "api"}), 201)
	e.want(e.do("POST", base+"/projects/api/environments", owner, map[string]string{"name": "Preview", "slug": "preview"}), 201)
	envSlugs := func(r resp) string {
		var out []string
		for _, x := range r.body["environments"].([]any) {
			out = append(out, x.(map[string]any)["slug"].(string))
		}
		return strings.Join(out, ",")
	}
	if got := envSlugs(e.want(e.do("GET", base+"/environments", owner), 200)); got != "production,staging,development,preview" {
		t.Errorf("org environments = %s", got)
	}
	if got := envSlugs(e.want(e.do("GET", base+"/environments?project=web", owner), 200)); got != "production,staging,development" {
		t.Errorf("web environments = %s", got)
	}

	// Viewers see environments but cannot change them.
	viewer := e.user("")
	e.addMember(orgID, viewer, kernel.RoleViewer)
	e.want(e.do("GET", base+"/projects/web/environments", viewer), 200)
	e.want(e.do("POST", base+"/projects/web/environments", viewer, map[string]string{"name": "X", "slug": "xx"}), 404)
	e.want(e.do("PATCH", base, viewer, map[string]string{"name": "Hacked"}), 404)

	// Project rename and delete.
	e.want(e.do("PATCH", base+"/projects/web", owner, map[string]string{"name": "Website", "slug": "site"}), 200)
	e.want(e.do("GET", base+"/projects/site/environments", owner), 200)
	e.want(e.do("DELETE", base+"/projects/site", owner), 204)
	e.want(e.do("GET", base+"/projects/site/environments", owner), 404)

	// Org update: requiring 2FA needs 2FA yourself.
	e.want(e.do("PATCH", base, owner, map[string]any{"requireTwoFactor": true}), 422)
	r = e.want(e.do("PATCH", base, owner+"+2fa", map[string]any{"requireTwoFactor": true, "name": "Renamed"}), 200)
	if r.body["name"] != "Renamed" || r.body["requireTwoFactor"] != true {
		t.Errorf("updated org = %s", r.raw)
	}
	// Only owners delete.
	admin := e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	e.want(e.do("DELETE", base, admin+"+2fa", map[string]string{"confirm": slug}), 404)
	// The slug must be typed to confirm.
	e.want(e.do("DELETE", base, owner+"+2fa"), 400)
	e.want(e.do("DELETE", base, owner+"+2fa", map[string]string{"confirm": "nope"}), 422)
	e.want(e.do("DELETE", base, owner+"+2fa", map[string]string{"confirm": slug}), 204)
	if e.aud.find("tenancy.org.deleted", orgID) == nil {
		t.Error("org deletion not audited")
	}
	e.want(e.do("GET", base, owner+"+2fa"), 404)
}

func TestInvitations(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin := e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	inv := "/api/v1/orgs/" + slug + "/invitations"
	email := uniq() + "@example.com"

	e.want(e.do("POST", inv, admin, map[string]string{"email": email, "role": "owner"}), 403) // above own role
	e.want(e.do("POST", inv, admin, map[string]string{"email": "nope", "role": "member"}), 422)
	r := e.want(e.do("POST", inv, admin, map[string]string{"email": email, "role": "member"}), 201)
	token := r.body["token"].(string)
	if ev := e.aud.find("tenancy.member.invited", ""); ev == nil || strings.Contains(strings.ToLower(ev.TargetID+ev.Action), token) {
		t.Errorf("audit invited = %+v", ev)
	}
	if got, err := e.ten.InvitationEmail(ctx, token); err != nil || got != email {
		t.Errorf("InvitationEmail = %q %v", got, err)
	}
	r = e.want(e.do("GET", "/api/v1/invitations/"+token, ""), 200)
	if r.body["email"] != email || r.body["role"] != "member" || r.body["orgName"] != "Org "+slug {
		t.Errorf("public invitation = %s", r.raw)
	}
	e.want(e.do("GET", "/api/v1/invitations/wrong", ""), 404)
	r = e.want(e.do("GET", inv, admin), 200)
	if !strings.Contains(r.raw, email) || strings.Contains(r.raw, token) {
		t.Errorf("invitation list = %s", r.raw)
	}

	// Email mismatch.
	e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", e.user("")), 403)
	// Signed out.
	e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", ""), 401)
	// Matching email (case-insensitive) joins with the invited role.
	invitee := e.user(strings.ToUpper(email))
	r = e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", invitee), 200)
	if org := r.body["org"].(map[string]any); org["slug"] != slug || org["role"] != "member" {
		t.Errorf("accepted org = %s", r.raw)
	}
	if e.aud.find("tenancy.member.joined", invitee) == nil {
		t.Error("member.joined not audited")
	}
	e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", invitee), 404) // used up
	if _, err := e.ten.InvitationEmail(ctx, token); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("accepted InvitationEmail err = %v", err)
	}
	// Inviting an existing member.
	e.want(e.do("POST", inv, admin, map[string]string{"email": email, "role": "viewer"}), 422)

	// Expiry.
	email2 := uniq() + "@example.com"
	r = e.want(e.do("POST", inv, admin, map[string]string{"email": email2, "role": "viewer"}), 201)
	token2, id2 := r.body["token"].(string), r.body["invitation"].(map[string]any)["id"].(string)
	if _, err := e.pool.Exec(ctx, `UPDATE tenancy.invitations SET expires_at = now() - interval '1 second' WHERE id = $1`, id2); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ten.InvitationEmail(ctx, token2); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("expired InvitationEmail err = %v", err)
	}
	e.want(e.do("GET", "/api/v1/invitations/"+token2, ""), 404)
	e.want(e.do("POST", "/api/v1/invitations/"+token2+"/accept", e.user(email2)), 404)

	// Revoke.
	r = e.want(e.do("POST", inv, admin, map[string]string{"email": uniq() + "@example.com", "role": "viewer"}), 201)
	id3 := r.body["invitation"].(map[string]any)["id"].(string)
	e.want(e.do("DELETE", inv+"/"+id3, admin), 204)
	e.want(e.do("GET", "/api/v1/invitations/"+r.body["token"].(string), ""), 404)

	// Email: without SMTP nothing is sent; with it the link goes out, names quoted.
	if r.body["emailed"] != false || len(e.mail.sent) != 0 {
		t.Errorf("emailed without SMTP: %s", r.raw)
	}
	e.mail.enabled = true
	if _, err := e.pool.Exec(ctx, `UPDATE auth.users SET name = 'Ann
"Evil" http://x' WHERE id = $1`, admin); err != nil {
		t.Fatal(err)
	}
	email4 := uniq() + "@example.com"
	r = e.want(e.do("POST", inv, admin, map[string]string{"email": email4, "role": "viewer"}), 201)
	token4, id4 := r.body["token"].(string), r.body["invitation"].(map[string]any)["id"].(string)
	if r.body["emailed"] != true || len(e.mail.sent) != 1 {
		t.Fatalf("not emailed: %s", r.raw)
	}
	m := e.mail.sent[0]
	if m.To[0] != email4 || m.Tag != "tenancy.invitation" || !strings.Contains(m.Text, "/invite/"+token4) ||
		!strings.HasPrefix(m.Text, `"Ann "Evil" http://x" invited you to join the organization "Org `+slug+`"`) || m.Subject != `Invitation to join "Org `+slug+`" on Pulseward` {
		t.Errorf("mail %+v", m)
	}
	if r = e.want(e.do("GET", inv, admin), 200); r.body["mailEnabled"] != true {
		t.Errorf("list: %s", r.raw)
	}
	// Resend: a new link, the old one stops working, emailed again; not above the caller's role.
	r = e.want(e.do("POST", inv+"/"+id4+"/resend", admin), 200)
	token5 := r.body["token"].(string)
	if token5 == token4 || r.body["emailed"] != true || len(e.mail.sent) != 2 || !strings.Contains(e.mail.sent[1].Text, "/invite/"+token5) {
		t.Errorf("resend: %s", r.raw)
	}
	e.want(e.do("GET", "/api/v1/invitations/"+token4, ""), 404)
	e.want(e.do("GET", "/api/v1/invitations/"+token5, ""), 200)
	if e.aud.find("tenancy.invitation.resent", id4) == nil {
		t.Error("resend not audited")
	}
	r = e.want(e.do("POST", inv, owner, map[string]string{"email": uniq() + "@example.com", "role": "owner"}), 201)
	e.want(e.do("POST", inv+"/"+r.body["invitation"].(map[string]any)["id"].(string)+"/resend", admin), 403)
	e.want(e.do("POST", inv+"/"+id3+"/resend", admin), 404) // revoked
}

func TestAPIKeys(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	keys := "/api/v1/orgs/" + slug + "/projects/web/keys"
	e.want(e.do("POST", keys, owner, map[string]string{"name": "", "module": "demo"}), 422)
	for _, mod := range []string{"", "nope", "auth", "tenancy"} { // only product modules
		e.want(e.do("POST", keys, owner, map[string]string{"name": "Backend", "module": mod}), 422)
	}
	r := e.want(e.do("POST", keys, owner, map[string]string{"name": "Backend", "module": "demo"}), 201)
	secret := r.body["secret"].(string)
	key := r.body["key"].(map[string]any)
	if !strings.HasPrefix(secret, "pwk_") || len(secret) != 36 || !strings.HasPrefix(secret, key["prefix"].(string)) {
		t.Fatalf("secret %q, key %v", secret, key)
	}
	ev := e.aud.find("tenancy.key.created", key["id"].(string))
	if ev == nil || ev.Meta["prefix"] != key["prefix"] {
		t.Errorf("audit key.created = %+v", ev)
	}
	for _, v := range ev.Meta {
		if v == secret {
			t.Error("audit meta contains the key")
		}
	}

	if _, _, _, err := e.ten.ResolveKey(ctx, "security", kernel.KeyIngest, secret); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("key for demo opened security: %v", err)
	}
	if _, _, _, err := e.ten.ResolveKey(ctx, "demo", kernel.KeyUpload, secret); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("ingest key opened upload routes: %v", err)
	}
	e.want(e.do("POST", keys, owner, map[string]string{"name": "CI", "module": "demo", "kind": "admin"}), 422)
	up := e.want(e.do("POST", keys, owner, map[string]string{"name": "CI", "module": "demo", "kind": "upload"}), 201).body["secret"].(string)
	if _, _, _, err := e.ten.ResolveKey(ctx, "demo", kernel.KeyUpload, up); err != nil {
		t.Errorf("upload key: %v", err)
	}
	if _, _, _, err := e.ten.ResolveKey(ctx, "demo", kernel.KeyIngest, up); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("upload key opened ingest routes: %v", err)
	}
	pr, org, proj, err := e.ten.ResolveKey(ctx, "demo", kernel.KeyIngest, secret)
	if err != nil || pr.Kind != kernel.PrincipalKey || pr.KeyID != key["id"] || org.ID != orgID || proj.Slug != "web" || proj.OrgID != orgID {
		t.Fatalf("ResolveKey = %+v %+v %+v %v", pr, org, proj, err)
	}
	r = e.want(e.do("GET", keys, owner), 200)
	if strings.Contains(r.raw, secret) || !strings.Contains(r.raw, `"lastUsedAt":"`) {
		t.Errorf("key list = %s", r.raw)
	}
	other := "x"
	if secret[35] == 'x' {
		other = "y"
	}
	for _, bad := range []string{"", "pwk_short", secret[:35] + other, "xyz_" + secret[4:]} {
		if _, _, _, err := e.ten.ResolveKey(ctx, "demo", kernel.KeyIngest, bad); !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("ResolveKey(%q) err = %v", bad, err)
		}
	}
	// Keys never pass the permission check.
	if ok, _ := e.ten.Can(ctx, pr, "demo.items.view", org, &proj); ok {
		t.Error("key principal passed Can")
	}

	// Members without keys.manage cannot see keys.
	member := e.user("")
	e.addMember(orgID, member, kernel.RoleMember)
	e.want(e.do("GET", keys, member), 404)

	e.want(e.do("DELETE", keys+"/"+key["id"].(string), owner), 204)
	if _, _, _, err := e.ten.ResolveKey(ctx, "demo", kernel.KeyIngest, secret); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("revoked key err = %v", err)
	}
	e.want(e.do("DELETE", keys+"/"+key["id"].(string), owner), 404)
	if ev := e.aud.find("tenancy.key.revoked", key["id"].(string)); ev == nil || ev.Meta["prefix"] != key["prefix"] {
		t.Errorf("audit key.revoked = %+v", ev)
	}
}

// TestCrossTenant: a member of org A reaches nothing of org B, by slug or by guessed IDs.
func TestCrossTenant(t *testing.T) {
	e := setup(t)
	alice, bob := e.user(""), e.user("")
	a, _ := e.org(alice)
	b, bID := e.org(bob)
	bobFriend := e.user("")
	e.addMember(bID, bobFriend, kernel.RoleViewer)

	// B's resources.
	r := e.want(e.do("POST", "/api/v1/orgs/"+b+"/projects/web/keys", bob, map[string]string{"name": "k", "module": "demo"}), 201)
	bKey := r.body["key"].(map[string]any)["id"].(string)
	r = e.want(e.do("POST", "/api/v1/orgs/"+b+"/invitations", bob, map[string]string{"email": uniq() + "@example.com", "role": "viewer"}), 201)
	bInv := r.body["invitation"].(map[string]any)["id"].(string)
	r = e.want(e.do("POST", "/api/v1/orgs/"+b+"/grants", bob, map[string]string{"userId": bobFriend, "permission": "demo.settings.manage"}), 201)
	bGrant := r.body["grants"].([]any)[0].(map[string]any)["id"].(string)
	r = e.want(e.do("GET", "/api/v1/orgs/"+b+"/projects/web/environments", bob), 200)
	bEnv := r.body["environments"].([]any)[0].(map[string]any)["id"].(string)

	ob := "/api/v1/orgs/" + b
	for _, c := range []struct{ method, path string }{
		{"GET", ob}, {"PATCH", ob}, {"DELETE", ob}, {"GET", ob + "/access"}, {"GET", ob + "/permissions"},
		{"DELETE", ob + "/membership"}, {"GET", ob + "/projects"}, {"POST", ob + "/projects"},
		{"PATCH", ob + "/projects/web"}, {"DELETE", ob + "/projects/web"},
		{"GET", ob + "/members"}, {"PATCH", ob + "/members/" + bobFriend}, {"DELETE", ob + "/members/" + bobFriend},
		{"GET", ob + "/invitations"}, {"POST", ob + "/invitations"}, {"DELETE", ob + "/invitations/" + bInv}, {"POST", ob + "/invitations/" + bInv + "/resend"},
		{"GET", ob + "/grants"}, {"POST", ob + "/grants"}, {"DELETE", ob + "/grants/" + bGrant},
		{"GET", ob + "/projects/web/environments"}, {"POST", ob + "/projects/web/environments"},
		{"PATCH", ob + "/projects/web/environments/" + bEnv}, {"DELETE", ob + "/projects/web/environments/" + bEnv},
		{"GET", ob + "/projects/web/keys"}, {"POST", ob + "/projects/web/keys"}, {"DELETE", ob + "/projects/web/keys/" + bKey},
	} {
		if r := e.do(c.method, c.path, alice, map[string]string{}); r.code != 404 {
			t.Errorf("%s %s as outsider: %d %s", c.method, c.path, r.code, r.raw)
		}
	}

	// B's IDs through A's URLs.
	oa := "/api/v1/orgs/" + a
	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"DELETE", oa + "/grants/" + bGrant, nil, 404},
		{"DELETE", oa + "/invitations/" + bInv, nil, 404},
		{"POST", oa + "/invitations/" + bInv + "/resend", nil, 404},
		{"DELETE", oa + "/projects/web/keys/" + bKey, nil, 404},
		{"PATCH", oa + "/projects/web/environments/" + bEnv, map[string]string{"name": "x"}, 404},
		{"DELETE", oa + "/projects/web/environments/" + bEnv, nil, 404},
		{"PATCH", oa + "/members/" + bobFriend, map[string]string{"role": "viewer"}, 404},
		{"DELETE", oa + "/members/" + bob, nil, 404},
		{"POST", oa + "/grants", map[string]string{"userId": bob, "permission": "demo.items.view"}, 422},
	} {
		if r := e.do(c.method, c.path, alice, c.body); r.code != c.want {
			t.Errorf("%s %s: %d %s, want %d", c.method, c.path, r.code, r.raw, c.want)
		}
	}
	if r := e.want(e.do("GET", oa+"/grants?user="+bobFriend, alice), 200); len(r.body["grants"].([]any)) != 0 {
		t.Errorf("A lists B's grants: %s", r.raw)
	}
	if r := e.want(e.do("GET", "/api/v1/orgs", alice), 200); strings.Contains(r.raw, b) {
		t.Errorf("org list leaks B: %s", r.raw)
	}

	// B is intact.
	if r := e.want(e.do("GET", ob+"/projects/web/keys", bob), 200); !strings.Contains(r.raw, bKey) || strings.Contains(r.raw, `"revokedAt":"`) {
		t.Errorf("B keys = %s", r.raw)
	}
	if r := e.want(e.do("GET", ob+"/grants", bob), 200); !strings.Contains(r.raw, bGrant) {
		t.Errorf("B grants = %s", r.raw)
	}
	if r := e.want(e.do("GET", ob+"/invitations", bob), 200); !strings.Contains(r.raw, bInv) {
		t.Errorf("B invitations = %s", r.raw)
	}
	if r := e.want(e.do("GET", ob+"/projects/web/environments", bob), 200); !strings.Contains(r.raw, bEnv) {
		t.Errorf("B environments = %s", r.raw)
	}
	if r := e.want(e.do("GET", ob+"/members", bob), 200); !strings.Contains(r.raw, bobFriend) {
		t.Errorf("B members = %s", r.raw)
	}
}

func TestNoSelfGrants(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin := e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	grants := "/api/v1/orgs/" + slug + "/grants"
	e.want(e.do("POST", grants, admin, map[string]string{"userId": admin, "permission": "demo.settings.manage"}), 403)
	e.want(e.do("POST", grants, owner, map[string]string{"userId": owner, "permission": "demo.items.view", "project": "web"}), 403)
	// So a demoted admin keeps nothing of the old role.
	e.want(e.do("PATCH", "/api/v1/orgs/"+slug+"/members/"+admin, owner, map[string]string{"role": "viewer"}), 200)
	org := kernel.Org{ID: orgID, Slug: slug}
	if ok, _ := e.ten.Can(context.Background(), userP(admin), "demo.settings.manage", org, nil); ok {
		t.Error("demoted admin keeps demo.settings.manage")
	}
}

// tenancy.projects.manage creates and renames projects; deleting one needs tenancy.projects.delete.
func TestProjectDeletePermission(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	m := e.user("")
	e.addMember(orgID, m, kernel.RoleMember)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.grants (org_id, user_id, permission) VALUES ($1, $2, 'tenancy.projects.manage')`, orgID, m); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/orgs/" + slug
	e.want(e.do("PATCH", base+"/projects/web", m, map[string]string{"name": "Website"}), 200)
	e.want(e.do("DELETE", base+"/projects/web", m), 404)

	// The migration that split the permissions copies existing grants (idempotent).
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.grants (org_id, user_id, permission, project_id, granted_by)
		SELECT $1, $2, 'security.settings.manage', id, $3 FROM tenancy.projects WHERE org_id = $1 AND slug = 'web'`, orgID, m, owner); err != nil {
		t.Fatal(err)
	}
	sql, err := os.ReadFile("migrations/0006_split_permissions.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := e.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	e.pool.QueryRow(ctx, `SELECT count(*) FROM tenancy.grants WHERE org_id = $1 AND user_id = $2 AND permission = 'tenancy.projects.delete' AND project_id IS NULL`, orgID, m).Scan(&n)
	if n != 1 {
		t.Fatalf("copied tenancy grants: %d", n)
	}
	e.pool.QueryRow(ctx, `SELECT count(*) FROM tenancy.grants WHERE org_id = $1 AND user_id = $2 AND permission = 'security.alerts.manage'
		AND project_id IS NOT NULL AND granted_by = $3`, orgID, m, owner).Scan(&n)
	if n != 1 {
		t.Fatalf("copied security grants: %d", n)
	}
	e.want(e.do("DELETE", base+"/projects/web", m), 204)
}

// TestInvitationInviterAuthority: an invitation is only as good as its inviter's authority at acceptance.
func TestInvitationInviterAuthority(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	base := "/api/v1/orgs/" + slug
	invite := func(by string, role kernel.Role) (token, email string) {
		email = uniq() + "@example.com"
		r := e.want(e.do("POST", base+"/invitations", by, map[string]string{"email": email, "role": string(role)}), 201)
		return r.body["token"].(string), email
	}
	accept := func(token, email string) resp {
		return e.do("POST", "/api/v1/invitations/"+token+"/accept", e.user(email))
	}
	pendingCount := func() int {
		var n int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM tenancy.invitations WHERE org_id = $1 AND accepted_at IS NULL`, orgID).Scan(&n)
		return n
	}

	// Still valid inviter.
	admin := e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	tok, email := invite(admin, kernel.RoleAdmin)
	e.want(accept(tok, email), 200)

	// Demoted inviter: invitations above the new role are deleted (and audited) at once...
	tokAdmin, emailAdmin := invite(admin, kernel.RoleAdmin)
	tokViewer, emailViewer := invite(admin, kernel.RoleViewer)
	before := pendingCount()
	e.want(e.do("PATCH", base+"/members/"+admin, owner, map[string]string{"role": "member"}), 200)
	if got := pendingCount(); got != before-1 {
		t.Errorf("pending after demotion = %d, want %d", got, before-1)
	}
	if ev := e.aud.find("tenancy.invitation.revoked", ""); ev == nil || ev.Meta["reason"] != "inviter_demoted" {
		t.Errorf("audit invitation.revoked = %+v", ev)
	}
	e.want(accept(tokAdmin, emailAdmin), 404)
	// ...and the rest fail at acceptance because a member no longer holds tenancy.members.manage.
	r := e.want(accept(tokViewer, emailViewer), 410)
	if !strings.Contains(r.raw, "invitation_invalid") {
		t.Errorf("demoted inviter accept = %s", r.raw)
	}

	// Inviter whose members.manage grant was removed.
	granted := e.user("")
	e.addMember(orgID, granted, kernel.RoleMember)
	r = e.want(e.do("POST", base+"/grants", owner, map[string]string{"userId": granted, "permission": "tenancy.members.manage"}), 201)
	tok, email = invite(granted, kernel.RoleViewer)
	for _, g := range r.body["grants"].([]any) {
		if g := g.(map[string]any); g["permission"] == "tenancy.members.manage" {
			e.want(e.do("DELETE", base+"/grants/"+g["id"].(string), owner), 204)
		}
	}
	e.want(accept(tok, email), 410)

	// Removed inviter: all of their pending invitations go.
	admin2 := e.user("")
	e.addMember(orgID, admin2, kernel.RoleAdmin)
	tok, email = invite(admin2, kernel.RoleViewer)
	e.want(e.do("DELETE", base+"/members/"+admin2, owner), 204)
	if ev := e.aud.find("tenancy.invitation.revoked", ""); ev == nil || ev.Meta["reason"] != "inviter_removed" {
		t.Errorf("audit invitation.revoked = %+v", ev)
	}
	e.want(accept(tok, email), 404)
	// Even if a row survived (e.g. inserted concurrently), acceptance rechecks membership.
	email = uniq() + "@example.com"
	if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.invitations (org_id, email, role, token_hash, invited_by)
		VALUES ($1, $2, 'viewer', $3, $4)`, orgID, email, hash("manual-"+email), admin2); err != nil {
		t.Fatal(err)
	}
	e.want(accept("manual-"+email, email), 410)
}

func TestSignInAndDomainPolicies(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	member := e.user("")
	e.addMember(orgID, member, kernel.RoleMember)
	base := "/api/v1/orgs/" + slug

	// The caller's own method must stay allowed (no self-lockout); values are validated.
	r := e.want(e.do("PATCH", base, owner+"#password", map[string]any{"allowedSignIn": []string{"google"}}), 422)
	if !strings.Contains(r.raw, "allowedSignIn") {
		t.Fatal(r.raw)
	}
	e.want(e.do("PATCH", base, owner+"#oauth:google", map[string]any{"allowedSignIn": []string{"Bad Value"}}), 422)
	r = e.want(e.do("PATCH", base, owner+"#oauth:google", map[string]any{"allowedSignIn": []string{"Google", "google"},
		"allowedEmailDomains": []string{"Example.com"}}), 200)
	if fmt.Sprint(r.body["allowedSignIn"]) != "[google]" || fmt.Sprint(r.body["allowedEmailDomains"]) != "[example.com]" {
		t.Fatalf("normalized: %v", r.body)
	}
	if ev := e.aud.find("tenancy.org.updated", orgID); ev == nil || fmt.Sprint(ev.Meta["allowedSignIn"]) != "[google]" {
		t.Errorf("audit: %+v", ev)
	}

	// Enforced at the permission check: password sessions are out, Google sessions in, org routes and org-wide routes alike.
	r = e.want(e.do("GET", base, member+"#password"), 403)
	if r.body["error"].(map[string]any)["code"] != "sign_in_method_required" {
		t.Fatal(r.raw)
	}
	e.want(e.do("GET", base+"/projects", member), 403) // unknown method (session from before methods were recorded)
	e.want(e.do("GET", base, member+"#oauth:google"), 200)
	if _, err := e.ten.ProjectsWith(context.Background(), kernel.Principal{Kind: kernel.PrincipalUser, UserID: member, Method: "password"},
		"demo.items.view", kernel.Org{ID: orgID, Slug: slug}); !errors.Is(err, kernel.ErrSignInMethod) {
		t.Errorf("ProjectsWith: %v", err)
	}
	// Non-members still get 404, not a hint that the org exists.
	e.want(e.do("GET", base, e.user("")+"#password"), 404)

	// Invitations only go to allowed domains; acceptance re-checks the current policy.
	gs := owner + "#oauth:google"
	r = e.want(e.do("POST", base+"/invitations", gs, map[string]string{"email": "x@other.org", "role": "member"}), 422)
	if !strings.Contains(r.raw, "example.com") {
		t.Fatal(r.raw)
	}
	invitee := e.user("bob-" + uniq() + "@example.com")
	var email string
	e.pool.QueryRow(context.Background(), `SELECT email FROM auth.users WHERE id = $1`, invitee).Scan(&email)
	r = e.want(e.do("POST", base+"/invitations", gs, map[string]string{"email": email, "role": "member"}), 201)
	token := r.body["token"].(string)
	e.want(e.do("PATCH", base, gs, map[string]any{"allowedEmailDomains": []string{"example.org"}}), 200)
	e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", invitee), 403)
	e.want(e.do("PATCH", base, gs, map[string]any{"allowedEmailDomains": []string{}, "allowedSignIn": []string{}}), 200)
	e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", invitee), 200)
	e.want(e.do("GET", base, member+"#password"), 200)
}

// An API token narrows its user's permissions to its scopes and org, everywhere Can is used.
func TestTokenScopes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	other, otherID := e.org(owner)
	org := kernel.Org{ID: orgID, Slug: slug}
	web := e.project(slug, "web")
	tok := kernel.Principal{Kind: kernel.PrincipalUser, UserID: owner, TokenID: "t", Scopes: []string{"demo.items.view", "tenancy.org.view"}, TokenOrg: orgID}

	for perm, want := range map[string]bool{"demo.items.view": true, "demo.items.edit": false, "tenancy.org.view": true, "tenancy.projects.manage": false} {
		proj := &web
		if perm == "tenancy.org.view" || perm == "tenancy.projects.manage" {
			proj = nil
		}
		if got, err := e.ten.Can(ctx, tok, perm, org, proj); err != nil || got != want {
			t.Errorf("token Can(%s) = %v, %v; want %v", perm, got, err, want)
		}
	}
	if got, _ := e.ten.Can(ctx, tok, "tenancy.org.view", kernel.Org{ID: otherID, Slug: other}, nil); got {
		t.Error("token restricted to one org reached another")
	}
	if ps, _ := e.ten.ProjectsWith(ctx, tok, "demo.items.edit", org); len(ps) != 0 {
		t.Errorf("ProjectsWith beyond scopes: %v", ps)
	}
	if ps, _ := e.ten.ProjectsWith(ctx, tok, "demo.items.view", org); len(ps) != 1 {
		t.Errorf("ProjectsWith within scopes: %v", ps)
	}

	// Over HTTP: the org list honours the org restriction, writes outside the scopes are 404,
	// the access endpoint reports only covered permissions.
	call := func(method, path, token string, body any) resp {
		rd := bytes.NewReader(nil)
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("X-Test-User", owner)
		req.Header.Set("X-Test-Token", token)
		req.Header.Set("Authorization", "Bearer pwt_test") // no CSRF header with a token
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		out := resp{code: rec.Code, raw: rec.Body.String()}
		_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
		return out
	}
	r := e.want(call("GET", "/api/v1/orgs", "*|"+orgID, nil), 200)
	if orgs := r.body["orgs"].([]any); len(orgs) != 1 || orgs[0].(map[string]any)["slug"] != slug {
		t.Errorf("org list of an org-restricted token: %s", r.raw)
	}
	if r := e.want(call("GET", "/api/v1/orgs", "*|", nil), 200); len(r.body["orgs"].([]any)) != 2 {
		t.Errorf("org list of an unrestricted token: %s", r.raw)
	}
	e.want(call("POST", "/api/v1/orgs/"+slug+"/projects", "*.*.view|", map[string]string{"name": "API", "slug": "api"}), 404)
	e.want(call("POST", "/api/v1/orgs/"+slug+"/projects", "tenancy.*|", map[string]string{"name": "API", "slug": "api"}), 201)
	e.want(call("POST", "/api/v1/orgs", "*|", map[string]string{"name": "New", "slug": "t-" + uniq()}), 403)
	e.want(call("DELETE", "/api/v1/orgs/"+slug+"/membership", "*.*.view|", nil), 403)
	r = e.want(call("GET", "/api/v1/orgs/"+slug+"/access?project=web", "demo.*,tenancy.org.view|", nil), 200)
	if perms := r.body["permissions"].([]any); len(perms) != 5 { // the four demo permissions and tenancy.org.view
		t.Errorf("access of a demo.* token: %s", r.raw)
	}
}

func TestDisabledModules(t *testing.T) {
	e := setup(t)
	alice, bob := e.user(""), e.user("")
	a, aID := e.org(alice)
	b, _ := e.org(bob)
	oa, ob := "/api/v1/orgs/"+a, "/api/v1/orgs/"+b

	// Org: product module IDs only, sorted and deduped, audited with the list.
	for _, bad := range [][]string{{"nope"}, {"tenancy"}, {"auth"}, {""}} {
		e.want(e.do("PATCH", oa, alice, map[string]any{"disabledModules": bad}), 422)
	}
	r := e.want(e.do("PATCH", oa, alice, map[string]any{"disabledModules": []string{"demo", "demo"}}), 200)
	if fmt.Sprint(r.body["disabledModules"]) != "[demo]" {
		t.Errorf("org disabledModules = %s", r.raw)
	}
	if ev := e.aud.find("tenancy.org.updated", aID); ev == nil || fmt.Sprint(ev.Meta["disabledModules"]) != "[demo]" {
		t.Errorf("org update audit = %+v", ev)
	}
	// Other fields keep the list.
	r = e.want(e.do("PATCH", oa, alice, map[string]any{"name": "Renamed"}), 200)
	if fmt.Sprint(r.body["disabledModules"]) != "[demo]" {
		t.Errorf("rename dropped disabledModules: %s", r.raw)
	}
	viewer := e.user("")
	e.addMember(aID, viewer, kernel.RoleViewer)
	e.want(e.do("PATCH", oa, viewer, map[string]any{"disabledModules": []string{}}), 404)

	// Project: shown in the project list, audited, validated.
	e.want(e.do("PATCH", oa+"/projects/web", alice, map[string]any{"disabledModules": []string{"x"}}), 422)
	e.want(e.do("PATCH", oa+"/projects/web", viewer, map[string]any{"disabledModules": []string{"demo"}}), 404)
	r = e.want(e.do("PATCH", oa+"/projects/web", alice, map[string]any{"disabledModules": []string{"demo"}}), 200)
	pid := r.body["project"].(map[string]any)["id"].(string)
	if ev := e.aud.find("tenancy.project.updated", pid); ev == nil || fmt.Sprint(ev.Meta["disabledModules"]) != "[demo]" {
		t.Errorf("project update audit = %+v", ev)
	}
	if r := e.want(e.do("GET", oa+"/projects", viewer), 200); !strings.Contains(r.raw, `"slug":"web","name":"Web","disabledModules":["demo"]`) {
		t.Errorf("projects = %s", r.raw)
	}

	// Another tenant can neither change nor see it.
	e.want(e.do("PATCH", ob, alice, map[string]any{"disabledModules": []string{"demo"}}), 404)
	e.want(e.do("PATCH", ob+"/projects/web", alice, map[string]any{"disabledModules": []string{"demo"}}), 404)
	if r := e.want(e.do("GET", ob, bob), 200); fmt.Sprint(r.body["disabledModules"]) != "[]" {
		t.Errorf("B org = %s", r.raw)
	}
	if r := e.want(e.do("GET", ob+"/projects", bob), 200); strings.Contains(r.raw, "disabledModules") {
		t.Errorf("B projects = %s", r.raw)
	}

	// An empty list enables everything again.
	r = e.want(e.do("PATCH", oa+"/projects/web", alice, map[string]any{"disabledModules": []string{}}), 200)
	if _, ok := r.body["project"].(map[string]any)["disabledModules"]; ok {
		t.Errorf("cleared project = %s", r.raw)
	}
}

// TestInvitationNeedsVerifiedEmail: with email on, someone who registered the invited address
// without proving it (open sign-up) cannot take the invitation, also not past the domain policy.
func TestInvitationNeedsVerifiedEmail(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	if _, err := e.pool.Exec(ctx, `UPDATE tenancy.organizations SET allowed_email_domains = '{corp.example}' WHERE id = $1`, orgID); err != nil {
		t.Fatal(err)
	}
	e.mail.mu.Lock()
	e.mail.enabled = true
	e.mail.mu.Unlock()
	victim := uniq() + "@corp.example"
	r := e.want(e.do("POST", "/api/v1/orgs/"+slug+"/invitations", owner, map[string]string{"email": victim, "role": "admin"}), 201)
	token := r.body["token"].(string)

	attacker := e.user(victim) // registered the victim's address, never verified it
	r = e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", attacker), 403)
	if !strings.Contains(r.raw, `"code":"email_unverified"`) {
		t.Errorf("unverified accept: %s", r.raw)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE auth.users SET email_verified_at = now() WHERE id = $1`, attacker); err != nil {
		t.Fatal(err)
	}
	e.want(e.do("POST", "/api/v1/invitations/"+token+"/accept", attacker), 200) // the owner of the address

	// Without email nothing can verify: unverified accounts accept as before.
	e.mail.mu.Lock()
	e.mail.enabled = false
	e.mail.mu.Unlock()
	other := uniq() + "@corp.example"
	r = e.want(e.do("POST", "/api/v1/orgs/"+slug+"/invitations", owner, map[string]string{"email": other, "role": "viewer"}), 201)
	e.want(e.do("POST", "/api/v1/invitations/"+r.body["token"].(string)+"/accept", e.user(other)), 200)
}

// TestInvitationAddressesAndLimits: invitations take only addresses core/mail can send to, and are
// limited per org and per user.
func TestInvitationAddressesAndLimits(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, _ := e.org(owner)
	inv := "/api/v1/orgs/" + slug + "/invitations"
	for _, bad := range []string{"a@b@example.com", "Bob <bob@example.com>", "a@example.com,b@example.com", "a@", `"a b"@example.com x`} {
		r := e.want(e.do("POST", inv, owner, map[string]string{"email": bad, "role": "viewer"}), 422)
		if !strings.Contains(r.raw, `"email"`) {
			t.Errorf("%q: %s", bad, r.raw)
		}
	}
	var id string
	for i := range 50 {
		r := e.want(e.do("POST", inv, owner, map[string]string{"email": fmt.Sprintf("u%d-%s@example.com", i, uniq()), "role": "viewer"}), 201)
		id = r.body["invitation"].(map[string]any)["id"].(string)
	}
	e.want(e.do("POST", inv, owner, map[string]string{"email": uniq() + "@example.com", "role": "viewer"}), 429)
	e.want(e.do("POST", inv+"/"+id+"/resend", owner), 429)
	// The per-user limit follows the user into a new org.
	slug2, _ := e.org(owner)
	e.want(e.do("POST", "/api/v1/orgs/"+slug2+"/invitations", owner, map[string]string{"email": uniq() + "@example.com", "role": "viewer"}), 429)
}
