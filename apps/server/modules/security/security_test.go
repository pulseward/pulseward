package security

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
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
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// These tests run through the real platform (tenancy keys, router, permission checks) against
// TEST_DATABASE_URL. Geolocation uses the clientinfo test database: 192.0.2.0/24 AT,
// 198.51.100.0/24 US, 2001:db8::/32 DE.

func TestMain(m *testing.M) {
	os.Setenv("PULSEWARD_GEOIP_DB", "../../internal/clientinfo/testdata/test.mmdb")
	os.Setenv("PULSEWARD_SECRET_KEY", "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	os.Exit(m.Run())
}

type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
}

type recAudit struct {
	mu     sync.Mutex
	events []kernel.AuditEvent
}

func (a *recAudit) Record(_ context.Context, e kernel.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

func (a *recAudit) has(action, target string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.events {
		if e.Action == action && (target == "" || e.TargetID == target) {
			return true
		}
	}
	return false
}

type otherModule struct{}

func (otherModule) Info() kernel.Info                { return kernel.Info{ID: "other", Label: "Other"} }
func (otherModule) Migrations() fs.FS                { return nil }
func (otherModule) Permissions() []kernel.Permission { return nil }
func (otherModule) Register(*kernel.Router) error    { return nil }

type env struct {
	t      *testing.T
	h      http.Handler
	pool   *pgxpool.Pool
	ten    *tenancy.Module
	audit  *recAudit
	notify *recNotify
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	aud, nt := &recAudit{}, &recNotify{}
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler), Audit: aud, Notify: nt}
	mux := http.NewServeMux()
	p := kernel.NewPlatform(deps, mux)
	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, auth.Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: "http://localhost"})
	ten.SetDirectory(au)
	p.SetCore(testAuth{}, ten, ten)
	mod := New(deps)
	mod.SetCore(au, ten)
	if err := p.Add(au, ten, mod, otherModule{}); err != nil {
		t.Fatal(err)
	}
	ten.SetModules(p.Modules())
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, pool: pool, ten: ten, audit: aud, notify: nt}
}

func uniq() string { return strings.ToLower(rand.Text()[:10]) }

func (e *env) do(method, path string, hdr map[string]string, body any) (int, http.Header, []byte) {
	e.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("X-Requested-With", "pulseward")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

func (e *env) user() string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.users (email, name) VALUES ($1, 'Test') RETURNING id::text`,
		uniq()+"@example.com").Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) post(path, user string, v any) []byte {
	e.t.Helper()
	code, _, body := e.do("POST", path, map[string]string{"X-Test-User": user}, v)
	if code != 201 {
		e.t.Fatalf("POST %s: %d %s", path, code, body)
	}
	return body
}

type proj struct{ org, slug, id, owner, key string }

func (p proj) api(path string) string { return "/api/v1/orgs/" + p.org + "/security" + path }
func (p proj) papi(path string) string {
	return "/api/v1/orgs/" + p.org + "/projects/" + p.slug + "/security" + path
}

// project creates an org (or a project in p.org when org != "") with a security ingest key.
func (e *env) project(org, owner string) proj {
	e.t.Helper()
	p := proj{org: org, slug: "p" + uniq(), owner: owner}
	if org == "" {
		p.org, p.owner = "t-"+uniq(), e.user()
		e.post("/api/v1/orgs", p.owner, map[string]string{"name": "Org", "slug": p.org})
	}
	e.post("/api/v1/orgs/"+p.org+"/projects", p.owner, map[string]string{"name": "App", "slug": p.slug})
	o, _ := e.ten.Org(context.Background(), p.org)
	kp, err := e.ten.Project(context.Background(), o, p.slug)
	if err != nil {
		e.t.Fatal(err)
	}
	p.id = kp.ID
	var r struct{ Secret string }
	_ = json.Unmarshal(e.post("/api/v1/orgs/"+p.org+"/projects/"+p.slug+"/keys", p.owner, map[string]string{"name": "k", "module": "security"}), &r)
	p.key = r.Secret
	return p
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func ev(typ string, f map[string]any) map[string]any {
	out := map[string]any{"id": newID(), "type": typ, "timestamp": time.Now().UTC().Format(time.RFC3339Nano)}
	for k, v := range f {
		out[k] = v
	}
	return out
}

type ingestResult struct {
	Accepted, Duplicates int
	Rejected             []rejection
}

func (e *env) send(p proj, events ...map[string]any) ingestResult {
	e.t.Helper()
	code, _, body := e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + p.key}, map[string]any{"events": events})
	if code != 200 {
		e.t.Fatalf("ingest: %d %s", code, body)
	}
	var r ingestResult
	_ = json.Unmarshal(body, &r)
	return r
}

func get[T any](e *env, path, user string) T {
	e.t.Helper()
	code, _, body := e.do("GET", path, map[string]string{"X-Test-User": user}, nil)
	if code != 200 {
		e.t.Fatalf("GET %s: %d %s", path, code, body)
	}
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

type findingList struct{ Findings []findingJSON }

func (e *env) findings(p proj, query string) []findingJSON {
	return get[findingList](e, p.api("/findings?"+query), p.owner).Findings
}

func hashOf(s string) string { // a fake SHA-256 hex for an email
	return fmt.Sprintf("%064x", []byte(s))[:64]
}

func failedLogin(ip, email string) map[string]any {
	return ev("auth.login.failed", map[string]any{"ip": ip, "actor": map[string]any{"emailHash": hashOf(email)}, "route": "/api/auth/login?token=x", "method": "post"})
}

func TestIngest(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	a := ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.10", "actor": map[string]any{"id": "u1"}, "userAgent": "Mozilla/5.0 (X11; Linux x86_64) Firefox/120.0",
		"route": "/login?code=secret", "attributes": map[string]any{"method": "password"}})
	r := e.send(p, a, ev("bad type!", nil), map[string]any{"id": "x"}, ev("auth.login.failed", map[string]any{"actor": map[string]any{"emailHash": "plain@example.com"}}))
	if r.Accepted != 1 || len(r.Rejected) != 3 || r.Rejected[0].Index != 1 {
		t.Fatalf("got %+v", r)
	}
	if r := e.send(p, a); r.Accepted != 0 || r.Duplicates != 1 {
		t.Fatalf("resend: %+v", r)
	}
	list := get[struct{ Events []eventJSON }](e, p.api("/events"), p.owner).Events
	if len(list) != 1 {
		t.Fatalf("events: %+v", list)
	}
	got := list[0]
	if got.Outcome != "succeeded" || got.Country != "AT" || got.IP != "" || got.IPHash == "" || got.Route != "/login" || got.Project != p.slug ||
		got.Client["browser"] != "Firefox" {
		t.Errorf("event: %+v", got)
	}
	// A country sent with the event wins over GeoIP (T1: Tor); XX means unknown.
	r = e.send(p, ev("auth.login.failed", map[string]any{"ip": "192.0.2.10", "country": "t1"}), ev("auth.login.failed", map[string]any{"ip": "192.0.2.10", "country": "XX"}),
		ev("auth.login.failed", map[string]any{"country": "Austria"}))
	if r.Accepted != 2 || len(r.Rejected) != 1 {
		t.Fatalf("country: %+v", r)
	}
	countries := map[string]bool{}
	for _, e := range get[struct{ Events []eventJSON }](e, p.api("/events?ip=192.0.2.10"), p.owner).Events {
		countries[e.Country] = true
		if e.Country == "T1" && (e.Client["countryCode"] != "T1" || e.Client["city"] != nil) {
			t.Errorf("client of a T1 event: %v", e.Client)
		}
	}
	if !countries["T1"] || !countries["AT"] || len(countries) != 2 {
		t.Errorf("countries: %v", countries)
	}
	// Filters: ip by address and account.
	if n := len(get[struct{ Events []eventJSON }](e, p.api("/events?ip=192.0.2.10&account=u1"), p.owner).Events); n != 1 {
		t.Errorf("filtered: %d", n)
	}
	if n := len(get[struct{ Events []eventJSON }](e, p.api("/events?ip=192.0.2.11"), p.owner).Events); n != 0 {
		t.Errorf("other ip: %d", n)
	}
	// Keys of another module do not open security ingestion.
	var k struct{ Secret string }
	_ = json.Unmarshal(e.post("/api/v1/orgs/"+p.org+"/projects/"+p.slug+"/keys", p.owner, map[string]string{"name": "o", "module": "other"}), &k)
	if code, _, _ := e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + k.Secret}, map[string]any{"events": []any{}}); code != 401 {
		t.Errorf("other module key: %d", code)
	}
	many := make([]map[string]any, maxEvents+1)
	for i := range many {
		many[i] = ev("custom.x", nil)
	}
	if code, _, _ := e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + p.key}, map[string]any{"events": many}); code != 413 {
		t.Errorf("too many: %d", code)
	}
}

func TestIsolation(t *testing.T) {
	e := newEnv(t)
	a, b := e.project("", ""), e.project("", "")
	for range 20 {
		e.send(a, failedLogin("203.0.113.9", "victim@a"))
	}
	fa := e.findings(a, "")
	if len(fa) == 0 {
		t.Fatal("no finding in a")
	}
	// b's owner sees nothing of a, through b's org or a's.
	if n := len(get[struct{ Events []eventJSON }](e, b.api("/events"), b.owner).Events); n != 0 {
		t.Errorf("b sees %d events", n)
	}
	if n := len(e.findings(b, "")); n != 0 {
		t.Errorf("b sees %d findings", n)
	}
	for _, path := range []string{a.api("/events"), a.api("/findings/" + fa[0].ID), a.api("/ips/203.0.113.9")} {
		if code, _, _ := e.do("GET", path, map[string]string{"X-Test-User": b.owner}, nil); code != 404 {
			t.Errorf("%s as stranger: %d", path, code)
		}
	}
	if code, _, _ := e.do("GET", b.api("/findings/"+fa[0].ID), map[string]string{"X-Test-User": b.owner}, nil); code != 404 {
		t.Errorf("finding of a through b: %d", code)
	}
	// Detection does not correlate across orgs: the same IP in b starts from zero.
	e.send(b, failedLogin("203.0.113.9", "victim@b"))
	if n := len(e.findings(b, "")); n != 0 {
		t.Errorf("b got %d findings from a's events", n)
	}
	// Actions on a project of another org: 404.
	if code, _, _ := e.do("POST", a.papi("/actions"), map[string]string{"X-Test-User": b.owner}, map[string]any{"type": "block", "kind": "ip", "value": "203.0.113.9"}); code != 404 {
		t.Errorf("foreign action: %d", code)
	}
}

func TestPermissions(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	viewer := e.user()
	// Invite-free membership: insert directly as tenancy does for accepted invitations.
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role)
		SELECT id, $2, 'viewer' FROM tenancy.organizations WHERE slug = $1`, p.org, viewer); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		e.send(p, failedLogin("198.51.100.4", "x@y"))
	}
	f := e.findings(p, "")
	if len(f) == 0 {
		t.Fatal("no findings")
	}
	if n := len(get[findingList](e, p.api("/findings"), viewer).Findings); n == 0 {
		t.Error("viewer cannot list findings")
	}
	h := map[string]string{"X-Test-User": viewer}
	if code, _, _ := e.do("PATCH", p.api("/findings/"+f[0].ID), h, map[string]any{"status": "resolved"}); code != 404 {
		t.Errorf("viewer triage: %d", code)
	}
	if code, _, _ := e.do("POST", p.papi("/actions"), h, map[string]any{"type": "block", "kind": "ip", "value": "198.51.100.4"}); code != 404 {
		t.Errorf("viewer action: %d", code)
	}
	if code, _, _ := e.do("PUT", p.papi("/policy"), h, map[string]any{"mode": "enforce", "autoBlockMinutes": 60}); code != 404 {
		t.Errorf("viewer policy: %d", code)
	}
	if code, _, _ := e.do("GET", p.papi("/policy"), h, nil); code != 200 {
		t.Errorf("viewer reads policy: %d", code)
	}
	// Owner triages and assigns.
	code, _, body := e.do("PATCH", p.api("/findings/"+f[0].ID), map[string]string{"X-Test-User": p.owner}, map[string]any{"status": "acknowledged", "assignee": "me"})
	if code != 200 || !strings.Contains(string(body), `"status":"acknowledged"`) || !strings.Contains(string(body), p.owner) {
		t.Errorf("triage: %d %s", code, body)
	}
	for q, want := range map[string]int{"status=acknowledged,resolved": 1, "status=open,resolved": 0, "status=open,bogus": -1} {
		code, _, _ := e.do("GET", p.api("/findings?"+q), map[string]string{"X-Test-User": p.owner}, nil)
		if want < 0 {
			if code != 422 {
				t.Errorf("%s: %d, want 422", q, code)
			}
		} else if n := len(e.findings(p, q)); n != want {
			t.Errorf("%s: %d findings, want %d", q, n, want)
		}
	}
	if code, _, _ := e.do("PATCH", p.api("/findings/"+f[0].ID), map[string]string{"X-Test-User": p.owner}, map[string]any{"assignee": e.user()}); code != 422 {
		t.Errorf("assign non-member: %d", code)
	}
}

func TestRules(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		rule   string
		events func() []map[string]any
	}{
		{"brute_force_ip", func() []map[string]any {
			var out []map[string]any
			for i := range 20 {
				out = append(out, failedLogin("203.0.113.20", fmt.Sprintf("u%d@x", i%3)))
			}
			return out
		}},
		{"brute_force_account", func() []map[string]any {
			var out []map[string]any
			for i := range 10 {
				out = append(out, failedLogin(fmt.Sprintf("203.0.113.%d", 100+i%2), "target@x"))
			}
			return out
		}},
		{"credential_stuffing", func() []map[string]any {
			var out []map[string]any
			for i := range 5 {
				out = append(out, failedLogin("203.0.113.30", fmt.Sprintf("victim%d@x", i)))
			}
			return out
		}},
		{"distributed_attack", func() []map[string]any {
			var out []map[string]any
			for i := range 5 {
				out = append(out, failedLogin(fmt.Sprintf("203.0.113.%d", 40+i), "popular@x"))
			}
			return out
		}},
		{"impossible_travel", func() []map[string]any {
			return []map[string]any{
				ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.5", "actor": map[string]any{"id": "traveller"}}),
				ev("auth.login.succeeded", map[string]any{"ip": "198.51.100.5", "actor": map[string]any{"id": "traveller"}}),
			}
		}},
		{"api_hammering", func() []map[string]any {
			var out []map[string]any
			for range 20 {
				out = append(out, ev("rate.limited", map[string]any{"ip": "203.0.113.50", "route": "/api/x"}))
			}
			return out
		}},
		{"probing", func() []map[string]any {
			var out []map[string]any
			for i := range 30 {
				out = append(out, ev("access.denied", map[string]any{"ip": "203.0.113.60", "route": fmt.Sprintf("/api/admin/%d", i), "status": 403}))
			}
			return out
		}},
		{"probing", func() []map[string]any { // unknown routes count too (access.not_found, e.g. from a PHP app's 404 handler)
			var out []map[string]any
			for i := range 30 {
				out = append(out, ev("access.not_found", map[string]any{"ip": "203.0.113.61", "route": fmt.Sprintf("/x%d", i), "status": 404}))
			}
			return out
		}},
		{"scanner", func() []map[string]any {
			return []map[string]any{
				ev("access.not_found", map[string]any{"ip": "203.0.113.62", "route": "/.env"}),
				ev("access.not_found", map[string]any{"ip": "203.0.113.62", "route": "/app/.git/config"}),
				ev("access.scanner", map[string]any{"ip": "203.0.113.62", "route": "/wp-login.php"}),
			}
		}},
		{"enumeration", func() []map[string]any {
			var out []map[string]any
			for i := range 10 {
				out = append(out, ev("auth.password_reset.requested", map[string]any{"ip": "203.0.113.63", "actor": map[string]any{"emailHash": hashOf(fmt.Sprintf("n%d@x", i))},
					"attributes": map[string]any{"reason": "unknown_user"}}))
			}
			return out
		}},
		{"signup_flood", func() []map[string]any {
			var out []map[string]any
			for i := range 10 {
				out = append(out, ev("auth.signup", map[string]any{"ip": "203.0.113.64", "actor": map[string]any{"id": fmt.Sprintf("new%d", i)}}))
			}
			return out
		}},
		{"reset_flood", func() []map[string]any {
			var out []map[string]any
			for i := range 5 {
				typ := "auth.password_reset.requested"
				if i%2 == 1 {
					typ = "auth.magic_link.requested"
				}
				out = append(out, ev(typ, map[string]any{"ip": fmt.Sprintf("203.0.113.%d", 65+i), "actor": map[string]any{"emailHash": hashOf("bombed@x")}}))
			}
			return out
		}},
		{"account_takeover", func() []map[string]any {
			old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
			return []map[string]any{
				ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.7", "actor": map[string]any{"id": "victim"}, "timestamp": old}),
				ev("auth.login.succeeded", map[string]any{"ip": "198.51.100.7", "actor": map[string]any{"id": "victim"}}),
				ev("auth.2fa.disabled", map[string]any{"ip": "198.51.100.7", "actor": map[string]any{"id": "victim"}}),
			}
		}},
		{"token_reuse", func() []map[string]any {
			return []map[string]any{ev("auth.token.reused", map[string]any{"ip": "198.51.100.8", "actor": map[string]any{"id": "copied"}})}
		}},
		{"bulk_export", func() []map[string]any {
			var out []map[string]any
			for range 10 {
				out = append(out, ev("data.export", map[string]any{"actor": map[string]any{"id": "exporter"}, "attributes": map[string]any{"kind": "members"}}))
			}
			return out
		}},
		{"webhook_forgery", func() []map[string]any {
			var out []map[string]any
			for range 5 {
				out = append(out, ev("webhook.signature_invalid", map[string]any{"ip": "203.0.113.75", "attributes": map[string]any{"source": "stripe"}}))
			}
			return out
		}},
		{"admin_burst", func() []map[string]any {
			var out []map[string]any
			for range 20 {
				out = append(out, ev("admin.action", map[string]any{"actor": map[string]any{"id": "admin1"}, "attributes": map[string]any{"action": "member.delete"}}))
			}
			return out
		}},
		{"sensitive_admin_action", func() []map[string]any {
			return []map[string]any{ev("admin.action", map[string]any{"actor": map[string]any{"id": "admin2"}, "severity": "critical"})}
		}},
		{"sdk_detection", func() []map[string]any {
			return []map[string]any{ev("detection.brute_force_ip", map[string]any{"ip": "203.0.113.70", "severity": "high",
				"attributes": map[string]any{"rule": "brute_force_ip", "subjectKind": "ip", "count": 20}})}
		}},
	}
	for _, c := range cases {
		t.Run(c.rule, func(t *testing.T) {
			p := e.project("", "")
			evs := c.events()
			// One short of the limit raises nothing (single-event rules aside).
			if len(evs) > 1 {
				e.send(p, evs[:len(evs)-1]...)
				if f := e.findings(p, "rule="+c.rule); len(f) != 0 {
					t.Fatalf("raised below the limit: %+v", f)
				}
				evs = evs[len(evs)-1:]
			}
			e.send(p, evs...)
			f := e.findings(p, "rule="+c.rule)
			if len(f) != 1 || f[0].Status != "open" || f[0].EventCount == 0 {
				t.Fatalf("findings: %+v", f)
			}
			d := get[struct {
				Finding  findingJSON
				Evidence []eventJSON
			}](e, p.api("/findings/"+f[0].ID), p.owner)
			if len(d.Evidence) == 0 {
				t.Error("no evidence")
			}
		})
	}
}

func TestNewCountryAndMultiApp(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	login := func(ip string) map[string]any {
		return ev("auth.login.succeeded", map[string]any{"ip": ip, "actor": map[string]any{"id": "nomad"}})
	}
	e.send(p, login("192.0.2.1"))
	e.send(p, login("192.0.2.2"))
	if n := len(e.findings(p, "rule=new_country")); n != 0 {
		t.Fatalf("same country raised %d", n)
	}
	e.send(p, login("2001:db8::1"))
	if n := len(e.findings(p, "rule=new_country")); n != 1 {
		t.Fatalf("new country: %d", n)
	}
	// multi_app: failures from one IP in two projects of the org.
	q := e.project(p.org, p.owner)
	for i := range 3 {
		e.send(p, failedLogin("203.0.113.80", fmt.Sprintf("a%d@x", i)))
	}
	if n := len(e.findings(p, "rule=multi_app")); n != 0 {
		t.Fatalf("one app raised %d", n)
	}
	e.send(q, failedLogin("203.0.113.80", "b@x"), failedLogin("203.0.113.80", "b@x"))
	f := e.findings(p, "rule=multi_app")
	if len(f) != 1 || len(f[0].Projects) != 2 {
		t.Fatalf("multi_app: %+v", f)
	}
}

// Takeover needs history: a change after a sign-in from a known IP raises nothing, nor does a first sign-in.
func TestTakeoverQuiet(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	e.send(p, ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.8", "actor": map[string]any{"id": "regular"}, "timestamp": old}),
		ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.8", "actor": map[string]any{"id": "regular"}}),
		ev("auth.password.changed", map[string]any{"actor": map[string]any{"id": "regular"}}))
	e.send(p, ev("auth.login.succeeded", map[string]any{"ip": "198.51.100.9", "actor": map[string]any{"id": "newbie"}}),
		ev("auth.passkey.added", map[string]any{"actor": map[string]any{"id": "newbie"}}))
	if f := e.findings(p, "rule=account_takeover"); len(f) != 0 {
		t.Fatalf("takeover without a new sign-in: %+v", f)
	}
}

// Automatic account blocks others can trigger carry exceptKnownIps; blocked countries reach the policy.
func TestExceptKnownIPsAndCountries(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	owner := map[string]string{"X-Test-User": p.owner}
	put := func(countries []string) (int, []byte) {
		code, _, body := e.do("PUT", p.papi("/policy"), owner, map[string]any{"mode": "enforce", "autoBlock": true, "autoBlockMinutes": 15, "blockCountries": countries})
		return code, body
	}
	for _, bad := range [][]string{{"XX"}, {"Tor"}, {"de1"}} {
		if code, body := put(bad); code != 422 || !strings.Contains(string(body), "blockCountries") {
			t.Errorf("countries %v: %d %s", bad, code, body)
		}
	}
	if code, body := put([]string{" t1", "RU", "ru", ""}); code != 200 {
		t.Fatalf("put policy: %d %s", code, body)
	}
	for i := range 10 {
		e.send(p, failedLogin(fmt.Sprintf("203.0.113.%d", 200+i%3), "locked@x"))
	}
	e.send(p, ev("admin.action", map[string]any{"actor": map[string]any{"id": "rogue"}, "severity": "critical"}))
	// A takeover or a reused token: the attacker's IP is known to the account, so no exception.
	e.send(p, ev("auth.token.reused", map[string]any{"ip": "198.51.100.9", "actor": map[string]any{"id": "copied"}}))
	_, _, body := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + p.key}, nil)
	var d policyDoc
	_ = json.Unmarshal(body, &d)
	if !slices.Equal(d.BlockCountries, []string{"RU", "T1"}) {
		t.Errorf("countries: %v", d.BlockCountries)
	}
	got := map[string]bool{}
	for _, b := range d.Blocklist {
		if b.Kind == "account" {
			got[b.Value] = b.ExceptKnownIps
		}
	}
	if except, ok := got[hashOf("locked@x")]; !ok || !except {
		t.Errorf("brute force victim block: %s", body)
	}
	if except, ok := got["rogue"]; !ok || except {
		t.Errorf("admin's own block: %s", body)
	}
	if except, ok := got["copied"]; !ok || except {
		t.Errorf("token reuse block: %s", body)
	}
}

func TestDedupAndSuppression(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	burst := func() {
		for range 10 {
			e.send(p, failedLogin("203.0.113.90", "dup@x"))
		}
	}
	burst()
	burst()
	f := e.findings(p, "rule=brute_force_account")
	if len(f) != 1 {
		t.Fatalf("dedup: %d findings", len(f))
	}
	if code, _, body := e.do("PATCH", p.api("/findings/"+f[0].ID), map[string]string{"X-Test-User": p.owner}, map[string]any{"status": "false_positive"}); code != 200 {
		t.Fatalf("false positive: %d %s", code, body)
	}
	burst()
	if f := e.findings(p, "rule=brute_force_account"); len(f) != 1 || f[0].Status != "false_positive" {
		t.Fatalf("suppression: %+v", f)
	}
}

func TestPolicyAndActions(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	auth := map[string]string{"Authorization": "Bearer " + p.key}
	code, hdr, body := e.do("GET", "/ingest/security/v1/policy", auth, nil)
	if code != 200 || hdr.Get("ETag") == "" || !strings.Contains(string(body), `"mode":"monitor"`) {
		t.Fatalf("policy: %d %s", code, body)
	}
	etag := hdr.Get("ETag")
	if code, _, _ := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": auth["Authorization"], "If-None-Match": etag}, nil); code != 304 {
		t.Errorf("unchanged policy: %d", code)
	}
	owner := map[string]string{"X-Test-User": p.owner}
	code, _, body = e.do("POST", p.papi("/actions"), owner, map[string]any{"type": "block", "kind": "ip", "value": "::ffff:203.0.113.7", "minutes": 30, "reason": "test"})
	if code != 201 {
		t.Fatalf("block: %d %s", code, body)
	}
	var created struct{ Action actionJSON }
	_ = json.Unmarshal(body, &created)
	if created.Action.Value != "203.0.113.7" || created.Action.ExpiresAt == nil || !created.Action.Active {
		t.Errorf("action: %+v", created.Action)
	}
	if !e.audit.has("security.action.created", created.Action.ID) {
		t.Error("block not audited")
	}
	code, hdr, body = e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": auth["Authorization"], "If-None-Match": etag}, nil)
	if code != 200 || hdr.Get("ETag") == etag || !strings.Contains(string(body), `"value":"203.0.113.7"`) {
		t.Fatalf("policy after block: %d %s", code, body)
	}
	// Emails are hashed before they are stored.
	code, _, body = e.do("POST", p.papi("/actions"), owner, map[string]any{"type": "step_up", "kind": "account", "value": "Someone@Example.com"})
	if code != 201 || strings.Contains(string(body), "example.com") {
		t.Errorf("step up: %d %s", code, body)
	}
	if code, _, body := e.do("POST", p.papi("/actions"), owner, map[string]any{"type": "block", "kind": "cidr", "value": "10.0.0.0/4"}); code != 422 {
		t.Errorf("wide cidr: %d %s", code, body)
	}
	code, _, body = e.do("POST", p.papi("/actions/"+created.Action.ID+"/revoke"), owner, nil)
	if code != 200 || !e.audit.has("security.action.revoked", created.Action.ID) {
		t.Fatalf("revoke: %d %s", code, body)
	}
	// A revoked block leaves the blocklist and goes to the clear list (the SDKs lift their local blocks).
	pol := func() policyDoc {
		_, _, body := e.do("GET", "/ingest/security/v1/policy", auth, nil)
		var d policyDoc
		_ = json.Unmarshal(body, &d)
		return d
	}
	if d := pol(); len(d.Blocklist) != 0 || len(d.Clear) != 1 || d.Clear[0] != (clearEntry{created.Action.ID, "ip", "203.0.113.7"}) {
		t.Errorf("revoked block: %+v", d)
	}
	// clear: ip or account only, in the clear list for a day, not revocable.
	if code, _, _ := e.do("POST", p.papi("/actions"), owner, map[string]any{"type": "clear", "kind": "cidr", "value": "203.0.113.0/24"}); code != 422 {
		t.Errorf("clear cidr: %d", code)
	}
	code, _, body = e.do("POST", p.papi("/actions"), owner, map[string]any{"type": "clear", "kind": "account", "value": "Lift@Example.com", "minutes": 5})
	var lift struct{ Action actionJSON }
	_ = json.Unmarshal(body, &lift)
	if code != 201 || lift.Action.ExpiresAt == nil || time.Until(*lift.Action.ExpiresAt) < 23*time.Hour {
		t.Fatalf("clear: %d %s", code, body)
	}
	if d := pol(); len(d.Clear) != 2 || d.Clear[1] != (clearEntry{lift.Action.ID, "account", accountKey("lift@example.com")}) {
		t.Errorf("clear entry: %+v", d.Clear)
	}
	if code, _, _ := e.do("POST", p.papi("/actions/"+lift.Action.ID+"/revoke"), owner, nil); code != 404 {
		t.Errorf("revoke clear: %d", code)
	}
	// Policy settings, audited, with validation.
	if code, _, _ := e.do("PUT", p.papi("/policy"), owner, map[string]any{"mode": "enforce", "autoBlockMinutes": 60, "rules": map[string]any{"nope": map[string]any{}}}); code != 422 {
		t.Errorf("unknown rule: %d", code)
	}
	for _, l := range []string{"javascript:alert({userId})", "https://app.example.com/users", "/users/{userId}"} {
		if code, _, _ := e.do("PUT", p.papi("/policy"), owner, map[string]any{"mode": "monitor", "autoBlockMinutes": 60, "userLink": l}); code != 422 {
			t.Errorf("user link %q: %d", l, code)
		}
	}
	code, _, body = e.do("PUT", p.papi("/policy"), owner, map[string]any{"mode": "enforce", "autoBlock": true, "autoBlockMinutes": 15,
		"userLink": "https://app.example.com/users/{userId}", "rules": map[string]any{"brute_force_ip": map[string]any{"enabled": true, "limit": 5, "windowSeconds": 600, "blockSeconds": 600}}})
	if code != 200 || !e.audit.has("security.policy.updated", p.id) {
		t.Fatalf("put policy: %d %s", code, body)
	}
	if _, _, body := e.do("GET", "/ingest/security/v1/policy", auth, nil); !strings.Contains(string(body), `"mode":"enforce"`) || !strings.Contains(string(body), `"brute_force_ip":{"enabled":true,"limit":5`) {
		t.Errorf("policy document: %s", body)
	}
	// Auto block: a new high finding blocks its IP for 15 minutes, audited.
	for range 5 {
		e.send(p, failedLogin("203.0.113.99", "auto@x"))
	}
	_, _, body = e.do("GET", "/ingest/security/v1/policy", auth, nil)
	if !strings.Contains(string(body), `"value":"203.0.113.99"`) {
		t.Fatalf("auto block missing: %s", body)
	}
	acts := get[struct{ Actions []actionJSON }](e, p.api("/actions?active=true"), p.owner).Actions
	if n := strings.Count(string(body), `"value":"203.0.113.99"`); n != 1 {
		t.Errorf("auto blocks of one IP: %d", n)
	}
	auto := false
	for _, a := range acts {
		if a.Automatic && a.Value == "203.0.113.99" {
			auto = e.audit.has("security.action.created", a.ID)
		}
	}
	if !auto {
		t.Errorf("auto block not listed or not audited: %+v", acts)
	}
	// IP profile knows the address from the finding although events store only the hash.
	prof := get[struct {
		IP       string
		Findings []findingJSON
		Actions  []actionJSON
	}](e, p.api("/ips/203.0.113.99"), p.owner)
	if prof.IP != "203.0.113.99" || len(prof.Findings) == 0 || len(prof.Actions) == 0 {
		t.Errorf("ip profile: %+v", prof)
	}
	acc := get[struct{ Stats profileStats }](e, p.api("/accounts/"+hashOf("auto@x")), p.owner)
	if acc.Stats.Failed != 5 || len(acc.Stats.Projects) != 1 {
		t.Errorf("account profile: %+v", acc)
	}
	// The user link of the project leads to the app's page of each user ID (escaped).
	e.send(p, ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.10", "actor": map[string]any{"id": "u/1", "emailHash": hashOf("auto@x")}}))
	links := get[struct{ UserLinks []userLink }](e, p.api("/accounts/u%2F1"), p.owner).UserLinks
	if len(links) != 1 || links[0] != (userLink{p.slug, "u/1", "https://app.example.com/users/u%2F1"}) {
		t.Errorf("user links: %+v", links)
	}
	ov := get[map[string]any](e, p.api("/overview"), p.owner)
	if ov["totals"].(map[string]any)["failedAuth"].(float64) != 5 || ov["setUp"] != true {
		t.Errorf("overview: %v", ov["totals"])
	}
}

func TestAlerts(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	owner := map[string]string{"X-Test-User": p.owner}
	if code, _, body := e.do("POST", p.papi("/alerts/rules"), owner, map[string]any{"name": "Pager", "enabled": true, "minSeverity": "high", "channels": []string{"nope"}}); code != 422 || !strings.Contains(string(body), "unknown channels") {
		t.Fatalf("unknown channel: %d %s", code, body)
	}
	code, _, body := e.do("POST", p.papi("/alerts/rules"), owner, map[string]any{"name": "Pager", "enabled": true, "minSeverity": "high", "channels": []string{"ch1"}})
	if code != 201 || !e.audit.has("security.alert_rule.created", "") {
		t.Fatalf("rule: %d %s", code, body)
	}
	for range 10 {
		e.send(p, failedLogin("203.0.113.120", "alert@x"))
	}
	got := e.notify.sent()
	if len(got) != 1 || got[0].Event != "finding.opened" || got[0].Severity != kernel.SeverityError || got[0].Project == nil || got[0].Project.ID != p.id {
		t.Fatalf("notifications: %+v", got)
	}
	for _, f := range got[0].Fields {
		if strings.Contains(f[1], "203.0.113") || strings.Contains(f[1], hashOf("alert@x")) {
			t.Errorf("notification carries the subject: %v", f)
		}
	}
	// A low severity finding does not reach a high rule.
	e.send(p, ev("auth.login.succeeded", map[string]any{"ip": "192.0.2.1", "actor": map[string]any{"id": "n1"}}), ev("auth.login.succeeded", map[string]any{"ip": "2001:db8::5", "actor": map[string]any{"id": "n1"}}))
	if n := len(e.notify.sent()); n != 1 {
		t.Errorf("low findings notified: %d", n)
	}
}

type recNotify struct {
	mu sync.Mutex
	ns []kernel.Notification
}

func (r *recNotify) Notify(_ context.Context, _ kernel.Org, _ []string, n kernel.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ns = append(r.ns, n)
	return nil
}

func (r *recNotify) ValidChannels(_ context.Context, _ kernel.Org, ids []string) ([]string, error) {
	var bad []string
	for _, id := range ids {
		if id != "ch1" && id != "ch2" {
			bad = append(bad, id)
		}
	}
	return bad, nil
}

func (r *recNotify) sent() []kernel.Notification {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ns)
}

// The raw IP a finding keeps is only shown for findings of projects in the request's scope.
func TestKnownIPScoped(t *testing.T) {
	e := newEnv(t)
	a := e.project("", "")
	b := e.project(a.org, a.owner)
	for range 20 {
		e.send(b, failedLogin("203.0.113.150", "z@x"))
	}
	// A successful sign-in in a: no rule fires there, so a has no finding with the address.
	e.send(a, ev("auth.login.succeeded", map[string]any{"ip": "203.0.113.150", "actor": map[string]any{"emailHash": hashOf("y@x")}}))
	type ov struct{ TopIps []ipRow }
	if got := get[ov](e, a.api("/overview?project="+a.slug), a.owner).TopIps; len(got) != 1 || got[0].IP != "" || got[0].Total != 1 {
		t.Errorf("project a sees b's finding IP: %+v", got)
	}
	if got := get[ov](e, a.api("/overview"), a.owner).TopIps; len(got) != 1 || got[0].IP != "203.0.113.150" {
		t.Errorf("org-wide: %+v", got)
	}
	acc := get[struct{ IPs []ipRow }](e, a.api("/accounts/"+hashOf("y@x")+"?project="+a.slug), a.owner)
	if len(acc.IPs) != 1 || acc.IPs[0].IP != "" {
		t.Errorf("account profile leaks: %+v", acc.IPs)
	}
	if p := get[struct{ IP string }](e, a.api("/ips/"+get[ov](e, a.api("/overview?project="+a.slug), a.owner).TopIps[0].IPHash+"?project="+a.slug), a.owner); p.IP != "" {
		t.Errorf("ip profile leaks: %q", p.IP)
	}
}

// The dashboard may address an account by email: it is hashed like the SDK hashes it.
func TestAccountByEmail(t *testing.T) {
	e := newEnv(t)
	a := e.project("", "")
	real := accountKey("Ann@Example.com ")
	if real != accountKey("ann@example.com") || len(real) != 64 || accountKey("user-1") != "user-1" {
		t.Fatalf("accountKey: %q", real)
	}
	e.send(a, ev("auth.login.failed", map[string]any{"ip": "203.0.113.160", "actor": map[string]any{"emailHash": real}}))
	acc := get[struct {
		Account string
		Stats   profileStats
	}](e, a.api("/accounts/ann@example.com"), a.owner)
	if acc.Account != real || acc.Stats.Events != 1 {
		t.Errorf("account by email: %+v", acc)
	}
	if evs := get[struct{ Events []map[string]any }](e, a.api("/events?account=ann@example.com"), a.owner).Events; len(evs) != 1 {
		t.Errorf("events by email: %d", len(evs))
	}
	// Another org's owner does not see it.
	b := e.project("", "")
	if got := get[struct{ Stats profileStats }](e, b.api("/accounts/ann@example.com"), b.owner); got.Stats.Events != 0 {
		t.Errorf("other org sees the account: %+v", got.Stats)
	}
}

func TestCoverage(t *testing.T) {
	e := newEnv(t)
	a, b := e.project("", ""), e.project("", "")
	e.send(a, failedLogin("203.0.113.20", "c@a"), ev("auth.password_reset.requested", nil), ev("auth.password_reset.requested", nil))
	type cov struct {
		Projects []struct {
			Project string
			Checks  []coverageItem
		}
	}
	seen := func(c cov, slug string) map[string]int {
		out := map[string]int{}
		for _, p := range c.Projects {
			if p.Project != slug {
				continue
			}
			for _, it := range p.Checks {
				if it.LastSeen != nil {
					out[it.Key] = it.Count
				}
			}
		}
		return out
	}
	got := seen(get[cov](e, a.api("/coverage"), a.owner), a.slug)
	if got["events"] != 3 || got["login_failed"] != 1 || got["password_reset"] != 2 || len(got) != 3 {
		t.Errorf("coverage of a: %v", got)
	}
	// b sees only its own (empty) project; a's org answers 404.
	cb := get[cov](e, b.api("/coverage"), b.owner)
	if len(cb.Projects) != 1 || cb.Projects[0].Project != b.slug || len(seen(cb, b.slug)) != 0 {
		t.Errorf("coverage of b: %+v", cb)
	}
	if code, _, _ := e.do("GET", a.api("/coverage"), map[string]string{"X-Test-User": b.owner}, nil); code != 404 {
		t.Errorf("a's coverage as stranger: %d", code)
	}
}
