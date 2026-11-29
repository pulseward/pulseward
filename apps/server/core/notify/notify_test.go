// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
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

var update = flag.Bool("update", false, "rewrite testdata/*.json")

var sample = message{
	Org:  kernel.Org{ID: "o1", Slug: "acme", Name: "Acme"},
	Time: time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC),
	Notification: kernel.Notification{
		Source: "errors", Event: "issue.new_issue", Severity: kernel.SeverityError,
		Title: "New issue WEB-42: TypeError: a < b & c", Body: "app.js in run",
		URL:     "https://pw.example/acme/errors/issues/WEB-42",
		Fields:  [][2]string{{"Level", "error"}, {"Environment", "production"}, {"Release", ""}, {"Events", "3"}},
		Project: &kernel.Project{ID: "p1", OrgID: "o1", Slug: "web", Name: "Web"},
		Data:    map[string]any{"issue": map[string]any{"shortId": "WEB-42", "number": 42}},
	},
}

// TestFormatGolden pins every channel type's body (go test ./core/notify -run Golden -update rewrites them).
func TestFormatGolden(t *testing.T) {
	for _, typ := range channelTypes {
		if typ == "email" {
			continue // TestFormatEmailGolden
		}
		b, err := format(typ, &sample, "0195f000-0000-7000-8000-00000000d001")
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		_ = json.Indent(&out, b, "", "  ")
		out.WriteByte('\n')
		path := "testdata/" + typ + ".json"
		if *update {
			if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out.Bytes(), want) {
			t.Errorf("%s:\n%s\nwant:\n%s", typ, out.Bytes(), want)
		}
	}
	if _, err := format("sms", &sample, ""); err == nil {
		t.Error("unknown type accepted")
	}
}

// TestFormatEmailGolden pins the email channel's subject, text and HTML (testdata/email.{txt,html}).
func TestFormatEmailGolden(t *testing.T) {
	ml := formatEmail(&sample, []string{"ops@example.com"})
	if ml.Subject != "🔴 [Web] New issue WEB-42: TypeError: a < b & c" || ml.To[0] != "ops@example.com" {
		t.Errorf("subject %q to %q", ml.Subject, ml.To)
	}
	for path, got := range map[string]string{"testdata/email.txt": ml.Text, "testdata/email.html": ml.HTML} {
		if *update {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s:\n%s\nwant:\n%s", path, got, want)
		}
	}
	sec := sample
	sec.Source, sec.Title = "security", "Brute force against one account"
	if got := formatEmail(&sec, nil).Subject; got != "🔴 🛡️ [Web] Brute force against one account" {
		t.Errorf("security subject %q", got)
	}
	evil := sample
	evil.Title, evil.URL = `<script>x</script>`, "javascript:alert(1)"
	if h := formatEmail(&evil, nil).HTML; strings.Contains(h, "<script>") || strings.Contains(h, "javascript:") {
		t.Errorf("unescaped: %s", h)
	}
}

func TestFormatEscaping(t *testing.T) {
	evil := sample
	evil.Title = "[click](https://evil.example) <!channel> *bold*"
	evil.Fields = [][2]string{{"Who", "<users/all>"}}
	for _, typ := range []string{"slack", "googlechat", "teams"} {
		b, _ := format(typ, &evil, "")
		if strings.Contains(string(b), "<!channel>") || strings.Contains(string(b), "<users/all>") {
			t.Errorf("%s: unescaped mention: %s", typ, b)
		}
	}
	if b, _ := format("teams", &evil, ""); strings.Contains(string(b), "[click](") {
		t.Errorf("teams: unescaped markdown: %s", b)
	}
	// Without a link there is no empty link either.
	noURL := sample
	noURL.URL = ""
	for _, typ := range []string{"slack", "discord", "teams", "googlechat"} {
		b, _ := format(typ, &noURL, "")
		if strings.Contains(string(b), `"url"`) || strings.Contains(string(b), "<|") {
			t.Errorf("%s without URL: %s", typ, b)
		}
	}
	// Alphorn: native fields, priority from severity, tags.
	for s, want := range map[kernel.Severity]int{kernel.SeverityCritical: 5, kernel.SeverityError: 4, kernel.SeverityWarning: 3,
		kernel.SeverityInfo: 2, kernel.SeverityResolved: 2} {
		m := sample
		m.Severity = s
		var a alphornBody
		b, _ := format("alphorn", &m, "")
		_ = json.Unmarshal(b, &a)
		if a.Priority != want {
			t.Errorf("alphorn priority for %s = %d, want %d", s, a.Priority, want)
		}
	}
}

func TestSignature(t *testing.T) {
	// Computed independently: python3 -c "import hmac,hashlib; print(hmac.new(b'whsec_0123456789abcdef', b'1795000000.{\"a\":1}', hashlib.sha256).hexdigest())"
	got := signature("whsec_0123456789abcdef", time.Unix(1795000000, 0), []byte(`{"a":1}`))
	if want := "t=1795000000,v1=96afd5096e504a3527b90c1d2321f32ba02a1fbd7c7ae63da2cd22b912ebfc83"; got != want {
		t.Fatalf("signature %q, want %q", got, want)
	}
}

func TestBackoff(t *testing.T) {
	for i, w := range []time.Duration{30 * time.Second, 2 * time.Minute, 8 * time.Minute, 32 * time.Minute} {
		if got := backoff(i + 1); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

// --- API and worker against Postgres ---

type testAuth struct{}

func (testAuth) Authenticate(r *http.Request) (kernel.Principal, error) {
	id := r.Header.Get("X-Test-User")
	if id == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	return kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, nil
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

func (a *recorder) json() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(a.events)
	return string(b)
}

// fakeMail records SendEach calls, one Mail per recipient; fail is returned once for every
// recipient when set, failFor per address.
type fakeMail struct {
	mu      sync.Mutex
	enabled bool
	sent    []kernel.Mail
	fail    error
	failFor map[string]error
}

func (f *fakeMail) Enabled() bool { return f.enabled }
func (f *fakeMail) SendEach(_ context.Context, m kernel.Mail) []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	errs := make([]error, len(m.To))
	for i, to := range m.To {
		if errs[i] = f.fail; errs[i] == nil {
			errs[i] = f.failFor[to]
		}
		if errs[i] == nil {
			one := m
			one.To = []string{to}
			f.sent = append(f.sent, one)
		}
	}
	f.fail = nil
	return errs
}

type permErr struct{}

func (permErr) Error() string   { return "SMTP recipient rejected (550)" }
func (permErr) Permanent() bool { return true }

// receiver is a TLS endpoint answering with the queued status codes (then 200).
type receiver struct {
	mu      sync.Mutex
	codes   []int
	bodies  [][]byte
	headers []http.Header
	paths   []string
	srv     *httptest.Server
}

func (rc *receiver) count() int { rc.mu.Lock(); defer rc.mu.Unlock(); return len(rc.bodies) }

type env struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
	ten  *tenancy.Module
	aud  *recorder
	m    *Module
	rc   *receiver
}

func setup(t *testing.T) *env {
	t.Helper()
	dsn := dbtest.URL(t)
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example/")
	rc := &receiver{}
	rc.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc.mu.Lock()
		defer rc.mu.Unlock()
		rc.bodies, rc.headers, rc.paths = append(rc.bodies, b), append(rc.headers, r.Header.Clone()), append(rc.paths, r.URL.Path)
		code := http.StatusOK
		if len(rc.codes) > 0 {
			code, rc.codes = rc.codes[0], rc.codes[1:]
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(rc.srv.Close)
	// Every request goes to rc, whatever the host (httptest listens on loopback, which safehttp refuses).
	prev := newClient
	newClient = func() *http.Client {
		addr := rc.srv.Listener.Addr().String()
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server, any host name
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}}}
	}
	t.Cleanup(func() { newClient = prev })

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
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
	m.SetMail(&fakeMail{})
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
	// Leftovers of other tests in the shared database must not reach this receiver.
	if _, err := pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'failed' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, h: mux, pool: pool, ten: ten, aud: aud, m: m, rc: rc}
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

func (e *env) want(method, path, user string, body any, code int) []byte {
	e.t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("X-Requested-With", "pulseward")
	if user != "" {
		req.Header.Set("X-Test-User", user)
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
	owner string
}

func (e *env) org() org {
	e.t.Helper()
	o := org{owner: e.user()}
	slug := "t-" + uniq()
	e.want("POST", "/api/v1/orgs", o.owner, map[string]string{"name": "Org " + slug, "slug": slug}, 201)
	ko, err := e.ten.Org(context.Background(), slug)
	if err != nil {
		e.t.Fatal(err)
	}
	o.Org = ko
	return o
}

func (e *env) member(o org, role kernel.Role) string {
	e.t.Helper()
	id := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role) VALUES ($1, $2, $3)`, o.ID, id, role); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func base(o org) string { return "/api/v1/orgs/" + o.Slug + "/notify" }

func (e *env) create(o org, body map[string]any) channelJSON {
	e.t.Helper()
	var r struct{ Channel channelJSON }
	if err := json.Unmarshal(e.want("POST", base(o)+"/channels", o.owner, body, 201), &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Channel
}

func (e *env) state(id string) (status, lastError string, attempts int, wait time.Duration) {
	e.t.Helper()
	var secs float64
	if err := e.pool.QueryRow(context.Background(), `SELECT status, last_error, attempts, EXTRACT(EPOCH FROM next_attempt_at - now())::float8
		FROM notify.deliveries WHERE channel_id = $1 ORDER BY created_at DESC LIMIT 1`, id).Scan(&status, &lastError, &attempts, &secs); err != nil {
		e.t.Fatal(err)
	}
	return status, lastError, attempts, time.Duration(secs * float64(time.Second))
}

func (e *env) due() {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `UPDATE notify.deliveries SET next_attempt_at = now() WHERE status = 'pending'`); err != nil {
		e.t.Fatal(err)
	}
}

func TestChannelAPI(t *testing.T) {
	e := setup(t)
	o := e.org()
	b := base(o)
	good := map[string]any{"name": "Ops Slack", "type": "slack", "url": "https://hooks.slack.com/services/T0/B0/s3cret"}

	// Permissions: strangers see nothing; every member may list names and types (to pick channels in
	// alert rules) but neither details nor changes.
	viewer, member, admin, stranger := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember), e.member(o, kernel.RoleAdmin), e.user()
	e.want("GET", b+"/channels", stranger, nil, 404)
	for _, u := range []string{viewer, member, stranger} {
		e.want("POST", b+"/channels", u, good, 404)
		e.want("GET", b+"/channels/details", u, nil, 404)
		e.want("GET", b+"/deliveries", u, nil, 404)
	}
	e.want("GET", b+"/channels", "", nil, 401)
	var r struct{ Channel channelJSON }
	_ = json.Unmarshal(e.want("POST", b+"/channels", admin, good, 201), &r)
	c := r.Channel
	if c.Name != "Ops Slack" || c.Type != "slack" || c.Host != "hooks.slack.com" || !c.Enabled || c.HasSecret || c.CreatedBy == nil || *c.CreatedBy != admin {
		t.Fatalf("created: %+v", c)
	}
	list := e.want("GET", b+"/channels", viewer, nil, 200)
	if want := `{"channels":[{"id":"` + c.ID + `","name":"Ops Slack","type":"slack","enabled":true}]}`; strings.TrimSpace(string(list)) != want {
		t.Fatalf("names list: %s", list)
	}
	list = append(list, e.want("GET", b+"/channels/details", admin, nil, 200)...)

	// The URL is sealed at rest and never returned or audited.
	var stored string
	_ = e.pool.QueryRow(context.Background(), `SELECT secret FROM notify.channels WHERE id = $1`, c.ID).Scan(&stored)
	for what, s := range map[string]string{"list": string(list), "db": stored, "audit": e.aud.json()} {
		if strings.Contains(s, "s3cret") {
			t.Errorf("secret in %s: %s", what, s)
		}
	}
	if sec, err := e.m.open(stored); err != nil || sec.URL != good["url"] {
		t.Fatalf("sealed: %+v %v", sec, err)
	}

	// Validation.
	var apiErr struct{ Error kernel.APIError }
	_ = json.Unmarshal(e.want("POST", b+"/channels", admin, map[string]any{"name": " ", "type": "sms"}, 422), &apiErr)
	for _, f := range []string{"name", "type", "url"} {
		if apiErr.Error.Fields[f] == "" {
			t.Errorf("no field error for %s: %+v", f, apiErr.Error.Fields)
		}
	}
	for _, u := range []string{"http://127.0.0.1:8080/", "http://169.254.169.254/latest", "ftp://example.com/", "https://localhost/x"} {
		apiErr.Error.Fields = nil
		_ = json.Unmarshal(e.want("POST", b+"/channels", admin, map[string]any{"name": "x", "type": "webhook", "url": u}, 422), &apiErr)
		if apiErr.Error.Fields["url"] == "" {
			t.Errorf("%s accepted", u)
		}
	}
	e.want("POST", b+"/channels", admin, map[string]any{"name": "x", "type": "slack", "url": "https://example.com", "secret": "abcdefghijklmnopq"}, 422)
	e.want("POST", b+"/channels", admin, map[string]any{"name": "x", "type": "webhook", "url": "https://example.com", "secret": "short"}, 422)
	e.want("POST", b+"/channels", admin, map[string]any{"name": "x", "bogus": 1}, 400)

	// Update keeps the stored URL when url is empty; a Generic webhook gets a signing secret.
	var u struct{ Channel channelJSON }
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, admin, map[string]any{"name": "Hooks", "type": "webhook", "enabled": false,
		"secret": "whsec_0123456789abcdef"}, 200), &u)
	if u.Channel.Name != "Hooks" || u.Channel.Type != "webhook" || u.Channel.Host != "hooks.slack.com" || u.Channel.Enabled || !u.Channel.HasSecret {
		t.Fatalf("updated: %+v", u.Channel)
	}
	_ = e.pool.QueryRow(context.Background(), `SELECT secret FROM notify.channels WHERE id = $1`, c.ID).Scan(&stored)
	if sec, _ := e.m.open(stored); sec.URL != good["url"] || sec.Secret != "whsec_0123456789abcdef" {
		t.Fatalf("kept: %+v", sec)
	}
	if strings.Contains(e.aud.json(), "whsec_") {
		t.Error("signing secret audited")
	}
	// Repointing the channel needs the secret again; the audit names the hosts, never the URL.
	moved := map[string]any{"name": "Hooks", "type": "webhook", "url": "https://attacker.example/collect"}
	apiErr.Error.Fields = nil
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, admin, moved, 422), &apiErr)
	if apiErr.Error.Fields["secret"] == "" {
		t.Fatalf("URL change kept the secret: %+v", apiErr.Error.Fields)
	}
	moved["secret"] = "whsec_fedcba9876543210"
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, admin, moved, 200), &u)
	_ = e.pool.QueryRow(context.Background(), `SELECT secret FROM notify.channels WHERE id = $1`, c.ID).Scan(&stored)
	if sec, _ := e.m.open(stored); sec.URL != moved["url"] || sec.Secret != "whsec_fedcba9876543210" || u.Channel.Host != "attacker.example" {
		t.Fatalf("moved: %+v %+v", sec, u.Channel)
	}
	if a := e.aud.json(); !strings.Contains(a, `"previousHost":"hooks.slack.com"`) || !strings.Contains(a, `"urlChanged":true`) || strings.Contains(a, "/collect") {
		t.Fatalf("URL change audit: %s", a)
	}
	e.want("PUT", b+"/channels/"+c.ID, admin, map[string]any{"name": "Hooks", "type": "webhook", "url": good["url"], "secret": ""}, 200)
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, admin, map[string]any{"name": "Hooks", "type": "webhook", "secret": ""}, 200), &u)
	if u.Channel.HasSecret || !u.Channel.Enabled {
		t.Fatalf("secret not removed: %+v", u.Channel)
	}

	// Test: sent synchronously, recorded in the delivery log.
	e.rc.codes = []int{200, 500}
	var tr struct {
		OK    bool
		Error string
	}
	_ = json.Unmarshal(e.want("POST", b+"/channels/"+c.ID+"/test", admin, nil, 200), &tr)
	if !tr.OK || e.rc.paths[0] != "/services/T0/B0/s3cret" || !strings.Contains(string(e.rc.bodies[0]), `"event":"test"`) {
		t.Fatalf("test: %+v %s", tr, e.rc.bodies[0])
	}
	_ = json.Unmarshal(e.want("POST", b+"/channels/"+c.ID+"/test", admin, nil, 200), &tr)
	if tr.OK || tr.Error != "HTTP 500" {
		t.Fatalf("failed test: %+v", tr)
	}
	var dl struct{ Deliveries []deliveryJSON }
	_ = json.Unmarshal(e.want("GET", b+"/deliveries?channel="+c.ID, admin, nil, 200), &dl)
	if len(dl.Deliveries) != 2 || dl.Deliveries[0].Status != "failed" || dl.Deliveries[0].LastError != "HTTP 500" ||
		dl.Deliveries[1].Status != "sent" || dl.Deliveries[0].ChannelName != "Hooks" {
		t.Fatalf("deliveries: %+v", dl.Deliveries)
	}
	_ = json.Unmarshal(e.want("GET", b+"/deliveries?status=sent", admin, nil, 200), &dl)
	if len(dl.Deliveries) != 1 {
		t.Fatalf("status filter: %+v", dl.Deliveries)
	}
	e.want("GET", b+"/deliveries?status=bogus", admin, nil, 422)
	var cl struct{ Channels []channelJSON }
	_ = json.Unmarshal(e.want("GET", b+"/channels/details", admin, nil, 200), &cl)
	if len(cl.Channels) != 1 || cl.Channels[0].Stats != (stats{Sent: 1, Failed: 1}) {
		t.Fatalf("stats: %+v", cl.Channels)
	}
	for _, a := range []string{"notify.channel.created", "notify.channel.updated", "notify.channel.tested"} {
		if !strings.Contains(e.aud.json(), a) {
			t.Errorf("not audited: %s", a)
		}
	}

	// Tenant isolation: another org's owner reaches nothing.
	other := e.org()
	ob := base(other)
	e.want("PUT", ob+"/channels/"+c.ID, other.owner, good, 404)
	e.want("DELETE", ob+"/channels/"+c.ID, other.owner, nil, 404)
	e.want("POST", ob+"/channels/"+c.ID+"/test", other.owner, nil, 404)
	_ = json.Unmarshal(e.want("GET", ob+"/channels/details", other.owner, nil, 200), &cl)
	_ = json.Unmarshal(e.want("GET", ob+"/deliveries?channel="+c.ID, other.owner, nil, 200), &dl)
	if len(cl.Channels) != 0 || len(dl.Deliveries) != 0 {
		t.Fatalf("other org sees %d channels, %d deliveries", len(cl.Channels), len(dl.Deliveries))
	}
	if unknown, _ := e.m.ValidChannels(context.Background(), other.Org, []string{c.ID, "nope"}); len(unknown) != 2 {
		t.Fatalf("ValidChannels across orgs: %v", unknown)
	}
	if unknown, _ := e.m.ValidChannels(context.Background(), o.Org, []string{c.ID}); len(unknown) != 0 {
		t.Fatalf("ValidChannels: %v", unknown)
	}
	e.want("PUT", b+"/channels/not-a-uuid", admin, good, 404)

	e.want("DELETE", b+"/channels/"+c.ID, admin, nil, 204)
	e.want("DELETE", b+"/channels/"+c.ID, admin, nil, 404)
	if !strings.Contains(e.aud.json(), "notify.channel.deleted") {
		t.Error("delete not audited")
	}
}

func TestNotifyAndWorker(t *testing.T) {
	e := setup(t)
	o := e.org()
	ctx := context.Background()
	hook := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in/s3cret", "secret": "whsec_0123456789abcdef"})
	alp := e.create(o, map[string]any{"name": "Alphorn", "type": "alphorn", "url": "https://alphorn.example/n/pub123", "secret": "ak_live_1"})
	off := e.create(o, map[string]any{"name": "Off", "type": "slack", "url": "https://hooks.slack.com/x", "enabled": false})
	foreign := e.create(e.org(), map[string]any{"name": "Theirs", "type": "slack", "url": "https://hooks.slack.com/y"})

	n := sample.Notification
	if err := e.m.Notify(ctx, o.Org, []string{hook.ID, off.ID, foreign.ID, "junk"}, n); err != nil {
		t.Fatal(err)
	}
	var queued int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM notify.deliveries WHERE org_id = $1`, o.ID).Scan(&queued)
	if queued != 1 {
		t.Fatalf("queued %d deliveries, want 1 (disabled, foreign and invalid channels skipped)", queued)
	}

	// Retries with backoff, then success.
	e.rc.codes = []int{500, 503}
	if err := e.m.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	if s, le, a, w := e.state(hook.ID); s != "pending" || a != 1 || le != "HTTP 500" || w < 25*time.Second || w > 35*time.Second {
		t.Fatalf("after attempt 1: %s %s %d %v", s, le, a, w)
	}
	_ = e.m.deliverDue(ctx) // not due yet
	if e.rc.count() != 1 {
		t.Fatalf("sent before the backoff passed: %d", e.rc.count())
	}
	e.due()
	_ = e.m.deliverDue(ctx)
	if _, _, a, w := e.state(hook.ID); a != 2 || w < 110*time.Second || w > 130*time.Second {
		t.Fatalf("after attempt 2: %d %v", a, w)
	}
	e.due()
	_ = e.m.deliverDue(ctx)
	if s, le, a, _ := e.state(hook.ID); s != "sent" || a != 3 || le != "" {
		t.Fatalf("after attempt 3: %s %s %d", s, le, a)
	}
	body, h := e.rc.bodies[2], e.rc.headers[2]
	var got webhookBody
	if err := json.Unmarshal(body, &got); err != nil || got.Event != "issue.new_issue" || got.Source != "errors" || got.Org.Slug != o.Slug ||
		got.Project == nil || got.Project.Slug != "web" || got.ID == "" || len(got.Fields) != 3 || e.rc.paths[2] != "/in/s3cret" {
		t.Fatalf("delivered %s", body)
	}
	if h.Get("X-Pulseward-Event") != "issue.new_issue" || h.Get("X-Pulseward-Delivery") != got.ID {
		t.Fatalf("headers: %v", h)
	}
	// The receiver can verify the signature over the raw body.
	sig := h.Get("X-Pulseward-Signature")
	ts, mac, _ := strings.Cut(strings.TrimPrefix(sig, "t="), ",v1=")
	hm := hmac.New(sha256.New, []byte("whsec_0123456789abcdef"))
	hm.Write([]byte(ts + "."))
	hm.Write(body)
	if !hmac.Equal([]byte(mac), []byte(hex.EncodeToString(hm.Sum(nil)))) {
		t.Fatalf("bad signature %q", sig)
	}

	// Alphorn: bearer API key and the native body.
	_ = e.m.Notify(ctx, o.Org, []string{alp.ID}, n)
	_ = e.m.deliverDue(ctx)
	var a alphornBody
	_ = json.Unmarshal(e.rc.bodies[3], &a)
	if e.rc.headers[3].Get("Authorization") != "Bearer ak_live_1" || a.Source != "pulseward" || a.Module != "errors" || a.Priority != 4 ||
		!strings.Contains(strings.Join(a.Tags, ","), "project:web") || e.rc.paths[3] != "/n/pub123" {
		t.Fatalf("alphorn: %v %s", e.rc.headers[3], e.rc.bodies[3])
	}

	// Five failures: failed for good; a 404 (revoked webhook) fails at once.
	e.rc.codes = []int{500, 500, 500, 500, 500}
	_ = e.m.Notify(ctx, o.Org, []string{hook.ID}, n)
	for range 5 {
		e.due()
		_ = e.m.deliverDue(ctx)
	}
	if s, le, at, _ := e.state(hook.ID); s != "failed" || at != 5 || le != "HTTP 500" {
		t.Fatalf("after 5 failures: %s %s %d", s, le, at)
	}
	e.rc.codes = []int{404}
	_ = e.m.Notify(ctx, o.Org, []string{hook.ID}, n)
	_ = e.m.deliverDue(ctx)
	if s, le, at, _ := e.state(hook.ID); s != "failed" || at != 1 || le != "HTTP 404" {
		t.Fatalf("404: %s %s %d", s, le, at)
	}
	if e.rc.count() != 10 {
		t.Fatalf("%d requests, want 10", e.rc.count())
	}
}

func TestImportWebhook(t *testing.T) {
	e := setup(t)
	o := e.org()
	id, err := e.m.ImportWebhook(context.Background(), o.Org, "Prod (hooks.example.com)", "generic", "https://hooks.example.com/x?token=s3cret")
	if err != nil {
		t.Fatal(err)
	}
	var cl struct{ Channels []channelJSON }
	_ = json.Unmarshal(e.want("GET", base(o)+"/channels/details", o.owner, nil, 200), &cl)
	if len(cl.Channels) != 1 || cl.Channels[0].ID != id || cl.Channels[0].Type != "webhook" || cl.Channels[0].Host != "hooks.example.com" {
		t.Fatalf("imported: %+v", cl.Channels)
	}
	if _, err := e.m.ImportWebhook(context.Background(), o.Org, "x", "generic", "http://10.0.0.1/"); err == nil {
		t.Error("private URL imported")
	}
}

func TestEmailChannel(t *testing.T) {
	e := setup(t)
	o := e.org()
	b := base(o)
	fm := &fakeMail{}
	e.m.SetMail(fm)
	viewer := e.member(o, kernel.RoleViewer)
	body := map[string]any{"name": "Ops mail", "type": "email", "recipients": []string{"ops@example.com", " OPS@example.com", "oncall@example.com"}}

	// Not offered without SMTP.
	if !strings.Contains(string(e.want("POST", b+"/channels", o.owner, body, 422)), "PULSEWARD_SMTP_HOST") {
		t.Error("email channel accepted without SMTP")
	}
	fm.enabled = true
	e.want("POST", b+"/channels", o.owner, map[string]any{"name": "x", "type": "email"}, 422)
	e.want("POST", b+"/channels", o.owner, map[string]any{"name": "x", "type": "email", "recipients": []string{"Bob <bob@example.com>"}}, 422)
	e.want("POST", b+"/channels", o.owner, map[string]any{"name": "x", "type": "email", "recipients": []string{"a@example.com"}, "url": "https://x.example"}, 422)
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("u%d@example.com", i)
	}
	e.want("POST", b+"/channels", o.owner, map[string]any{"name": "x", "type": "email", "recipients": many}, 422)

	ch := e.create(o, body)
	if strings.Join(ch.Recipients, ",") != "ops@example.com,oncall@example.com" || ch.Host != "" {
		t.Fatalf("created %+v", ch)
	}
	// Recipients are personal data: not in the viewer list, not in audit meta (count only).
	if strings.Contains(string(e.want("GET", b+"/channels", viewer, nil, 200)), "example.com") {
		t.Error("viewer list leaks recipients")
	}
	if !strings.Contains(string(e.want("GET", b+"/channels/details", o.owner, nil, 200)), `"recipients":["ops@example.com","oncall@example.com"]`) {
		t.Error("details lack recipients")
	}
	if a := e.aud.json(); strings.Contains(a, "ops@example.com") || !strings.Contains(a, `"recipients":2`) {
		t.Errorf("audit: %s", a)
	}
	// Update without recipients keeps them.
	var upd struct{ Channel channelJSON }
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+ch.ID, o.owner, map[string]any{"name": "Renamed", "type": "email"}, 200), &upd)
	if len(upd.Channel.Recipients) != 2 {
		t.Errorf("recipients after update: %v", upd.Channel.Recipients)
	}

	// Test sends right away through SMTP; a permanent SMTP error is recorded as failed.
	if r := string(e.want("POST", b+"/channels/"+ch.ID+"/test", o.owner, nil, 200)); !strings.Contains(r, `"ok":true`) {
		t.Fatalf("test: %s", r)
	}
	fm.mu.Lock()
	if len(fm.sent) != 2 || fm.sent[0].Subject != "🔵 Test notification from Pulseward" || len(fm.sent[0].To) != 1 || fm.sent[0].HTML == "" {
		t.Errorf("sent %+v", fm.sent)
	}
	fm.sent = nil
	fm.mu.Unlock()

	ctx := context.Background()
	fm.fail = permErr{}
	if err := e.m.Notify(ctx, o.Org, []string{ch.ID}, sample.Notification); err != nil {
		t.Fatal(err)
	}
	if err := e.m.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	if status, lastErr, _, _ := e.state(ch.ID); status != "failed" || lastErr != "2 of 2 recipients failed: SMTP recipient rejected (550)" {
		t.Errorf("permanent: %s %q", status, lastErr)
	}
	fm.fail = errors.New("SMTP connect timed out")
	_ = e.m.Notify(ctx, o.Org, []string{ch.ID}, sample.Notification)
	_ = e.m.deliverDue(ctx)
	if status, lastErr, _, _ := e.state(ch.ID); status != "pending" || lastErr != "2 of 2 recipients failed: SMTP connect timed out" {
		t.Errorf("temporary: %s %q", status, lastErr)
	}
	e.due()
	_ = e.m.deliverDue(ctx)
	if status, _, attempts, _ := e.state(ch.ID); status != "sent" || attempts != 2 {
		t.Errorf("retry: %s %d", status, attempts)
	}

	// One recipient failing temporarily: the other gets it, the retry goes to the failed one only.
	fm.mu.Lock()
	fm.sent, fm.failFor = nil, map[string]error{"oncall@example.com": errors.New("SMTP recipient rejected (451)")}
	fm.mu.Unlock()
	_ = e.m.Notify(ctx, o.Org, []string{ch.ID}, sample.Notification)
	_ = e.m.deliverDue(ctx)
	if status, lastErr, _, _ := e.state(ch.ID); status != "pending" || lastErr != "1 of 2 recipients failed: SMTP recipient rejected (451)" {
		t.Errorf("partial temporary: %s %q", status, lastErr)
	}
	var done []string
	_ = e.pool.QueryRow(ctx, `SELECT email_done FROM notify.deliveries WHERE channel_id = $1 ORDER BY created_at DESC LIMIT 1`, ch.ID).Scan(&done)
	if len(done) != 1 || strings.Contains(done[0], "@") {
		t.Errorf("email_done %q", done)
	}
	fm.mu.Lock()
	fm.failFor = nil
	fm.mu.Unlock()
	e.due()
	_ = e.m.deliverDue(ctx)
	if status, lastErr, _, _ := e.state(ch.ID); status != "sent" || lastErr != "" {
		t.Errorf("partial retried: %s %q", status, lastErr)
	}
	fm.mu.Lock()
	if len(fm.sent) != 2 || fm.sent[0].To[0] != "ops@example.com" || fm.sent[1].To[0] != "oncall@example.com" {
		t.Errorf("partial sends %+v", fm.sent)
	}
	// One recipient rejected permanently: sent to the other, the failure noted.
	fm.failFor = map[string]error{"oncall@example.com": permErr{}}
	fm.mu.Unlock()
	_ = e.m.Notify(ctx, o.Org, []string{ch.ID}, sample.Notification)
	_ = e.m.deliverDue(ctx)
	if status, lastErr, _, _ := e.state(ch.ID); status != "sent" || lastErr != "1 of 2 recipients failed: SMTP recipient rejected (550)" {
		t.Errorf("partial permanent: %s %q", status, lastErr)
	}
	fm.mu.Lock()
	fm.failFor = nil
	fm.mu.Unlock()

	// Tests are rate limited per channel (10 per hour; one was sent above).
	for range 9 {
		e.want("POST", b+"/channels/"+ch.ID+"/test", o.owner, nil, 200)
	}
	e.want("POST", b+"/channels/"+ch.ID+"/test", o.owner, nil, 429)

	// Switching to a webhook needs a URL and drops the recipients.
	e.want("PUT", b+"/channels/"+ch.ID, o.owner, map[string]any{"name": "Hook", "type": "webhook"}, 422)
	upd.Channel = channelJSON{}
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+ch.ID, o.owner, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/x"}, 200), &upd)
	if upd.Channel.Recipients != nil || upd.Channel.Host != "hooks.example.com" {
		t.Errorf("switched: %+v", upd.Channel)
	}
	if _, err := e.m.ImportWebhook(ctx, o.Org, "x", "email", "https://x.example"); err == nil {
		t.Error("email import accepted")
	}
}
