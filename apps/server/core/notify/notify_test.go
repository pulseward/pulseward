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
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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
		URL:      "https://pw.example/acme/errors/issues/WEB-42",
		Fields:   [][2]string{{"Level", "error"}, {"Environment", "production"}, {"Release", ""}, {"Events", "3"}},
		Project:  &kernel.Project{ID: "p1", OrgID: "o1", Slug: "web", Name: "Web"},
		Data:     map[string]any{"issue": map[string]any{"shortId": "WEB-42", "number": 42}},
		DedupKey: "errors:r1:i1",
	},
}

// testToken has the shape of a bot token (not a real one).
const testToken = "123456789:AAHtest_token-0123456789abcdefghij"

// testSecrets are the opened settings build needs per type (test values, no real keys).
var testSecrets = map[string]secrets{
	"pagerduty": {URL: vendorURL("pagerduty", "us"), Secret: "0123456789abcdef0123456789abcdef"},
	"ntfy":      {URL: "https://ntfy.example/base/pw-alerts", Secret: "tk_test0123"},
	"telegram":  {URL: vendorURL("telegram", ""), Secret: testToken, ChatID: "-1001234567890"},
	"claude":    {URL: testFireURL, Secret: "sk-ant-oat01-test"},
	"grok":      {URL: "https://api2.cursor.sh/automations/webhook/a1", Secret: "gb_test"},
	"github":    {URL: "https://github.com/acme/web", Secret: "github_pat_test"},
}

func golden(t *testing.T, path string, b []byte) {
	t.Helper()
	var out bytes.Buffer
	_ = json.Indent(&out, b, "", "  ")
	out.WriteByte('\n')
	if *update {
		if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Errorf("%s:\n%s\nwant:\n%s", path, out.Bytes(), want)
	}
}

// TestFormatGolden pins every channel type's body (go test ./core/notify -run Golden -update rewrites them).
func TestFormatGolden(t *testing.T) {
	for _, typ := range channelTypes {
		if typ == "email" || typ == "push" {
			continue // TestFormatEmailGolden, TestPushChannel
		}
		rq, err := build(typ, testSecrets[typ], &sample, "0195f000-0000-7000-8000-00000000d001")
		if err != nil {
			t.Fatal(err)
		}
		golden(t, "testdata/"+typ+".json", rq.body)
	}
	// PagerDuty resolves what the same DedupKey opened.
	res := sample
	res.Severity, res.Title = kernel.SeverityResolved, "Resolved WEB-42"
	rq, err := build("pagerduty", testSecrets["pagerduty"], &res, "0195f000-0000-7000-8000-00000000d001")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "testdata/pagerduty-resolve.json", rq.body)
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
	if b, _ := format("discord", &evil, ""); strings.Contains(string(b), "[click](") {
		t.Errorf("discord: unescaped markdown: %s", b)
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

// TestVendorRequests: where PagerDuty, ntfy and Telegram requests go, their auth, PagerDuty's
// resolution rules and Telegram's HTML and length rules.
func TestVendorRequests(t *testing.T) {
	id := "0195f000-0000-7000-8000-00000000d001"
	rq, _ := build("pagerduty", testSecrets["pagerduty"], &sample, id)
	if rq.url != "https://events.pagerduty.com/v2/enqueue" || !strings.Contains(string(rq.body), `"dedup_key":"errors:r1:i1"`) {
		t.Errorf("pagerduty: %s %s", rq.url, rq.body)
	}
	if regionOf("pagerduty", hostOf(vendorURL("pagerduty", "eu"))) != "eu" || regionOf("pagerduty", hostOf(vendorURL("pagerduty", ""))) != "us" ||
		regionOf("telegram", "api.telegram.org") != "" {
		t.Error("regionOf")
	}
	// A resolution without a key has nothing to resolve: an informational trigger keyed by the delivery.
	res := sample
	res.Severity, res.DedupKey = kernel.SeverityResolved, ""
	if rq, _ = build("pagerduty", testSecrets["pagerduty"], &res, id); !strings.Contains(string(rq.body), `"event_action":"trigger"`) ||
		!strings.Contains(string(rq.body), `"severity":"info"`) || !strings.Contains(string(rq.body), `"dedup_key":"`+id+`"`) {
		t.Errorf("pagerduty keyless resolution: %s", rq.body)
	}
	// Fields live under their own key: a field named "org" leaves the fixed org key alone.
	clash := sample
	clash.Fields = [][2]string{{"org", "spoofed"}}
	rq, _ = build("pagerduty", testSecrets["pagerduty"], &clash, id)
	var pd struct {
		Payload struct {
			Details map[string]any `json:"custom_details"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(rq.body, &pd)
	if f, _ := pd.Payload.Details["fields"].(map[string]any); pd.Payload.Details["org"] != "Acme" || f["org"] != "spoofed" {
		t.Errorf("pagerduty fields: %s", rq.body)
	}
	rq, _ = build("ntfy", testSecrets["ntfy"], &sample, id)
	if rq.url != "https://ntfy.example/base/" || rq.header["Authorization"] != "Bearer tk_test0123" || !strings.Contains(string(rq.body), `"topic":"pw-alerts"`) {
		t.Errorf("ntfy: %s %v %s", rq.url, rq.header, rq.body)
	}
	for _, u := range []string{"https://ntfy.sh", "https://ntfy.sh/", "https://ntfy.sh/a b", "https://ntfy.sh/topic?x=1"} {
		if _, _, msg := ntfyTopic(u); msg == "" {
			t.Errorf("ntfy topic URL %q accepted", u)
		}
	}
	// ntfy's message limit is in bytes: multi-byte text is cut on a character boundary.
	long := sample
	long.Body = strings.Repeat("ä", 5000)
	rq, _ = build("ntfy", testSecrets["ntfy"], &long, id)
	var nt struct{ Message string }
	if _ = json.Unmarshal(rq.body, &nt); len(nt.Message) > ntfyMaxMessage || !utf8.ValidString(nt.Message) || !strings.HasSuffix(nt.Message, "ä…") {
		t.Errorf("ntfy message %d bytes", len(nt.Message))
	}

	rq, _ = build("telegram", testSecrets["telegram"], &sample, id)
	if rq.url != "https://api.telegram.org/bot"+testToken+"/sendMessage" || strings.Contains(string(rq.body), "message_thread_id") {
		t.Errorf("telegram: %s %s", rq.url, rq.body)
	}
	tgText := func(m *message) string {
		t.Helper()
		var tg struct{ Text string }
		rq, err := build("telegram", testSecrets["telegram"], m, id)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(rq.body, &tg)
		return tg.Text
	}
	// Notification text cannot add tags or links: only <, > and & are escaped in text, " too in the href.
	evil := sample
	evil.Title, evil.Body, evil.URL = `<a href="https://evil.example">x</a>`, `<b>&"'`, "javascript:alert(1)"
	if got, want := tgText(&evil), "<b>🔴 [Web] &lt;a href=\"https://evil.example\"&gt;x&lt;/a&gt;</b>\n&lt;b&gt;&amp;\"'\n"; !strings.HasPrefix(got, want) ||
		strings.Contains(got, "javascript:") || strings.Contains(got, "<a ") {
		t.Errorf("telegram escaping:\n%s\nwant prefix:\n%s", got, want)
	}
	quoted := sample
	quoted.URL = `https://pw.example/a?q="x"&b=<1>`
	if got := tgText(&quoted); !strings.Contains(got, `<a href="https://pw.example/a?q=&quot;x&quot;&amp;b=&lt;1&gt;">Open in Pulseward</a>`) {
		t.Errorf("telegram href: %s", got)
	}
	bad := testSecrets["telegram"]
	bad.Secret = "1:x/../../other"
	if _, err := build("telegram", bad, &sample, id); err == nil {
		t.Error("telegram token with a path accepted")
	}
	// Telegram counts the visible text in UTF-16 code units: emoji (2 units) and entities
	// (&amp; = 1) included; a cut never splits an entity or a tag.
	visible := func(s string) string {
		s = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(s, "")
		return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`).Replace(s)
	}
	for _, body := range []string{strings.Repeat("😀", 3000), strings.Repeat("&", 5000), strings.Repeat("x", 4060) + "<&>"} {
		long := sample
		long.Body = body
		for range 40 {
			long.Fields = append(long.Fields, [2]string{strings.Repeat("n", 60), strings.Repeat("😀&", 150)})
		}
		got := tgText(&long)
		if n := utf16Len(visible(got)); n > telegramLimit || n < telegramLimit-600 {
			t.Errorf("telegram text %d UTF-16 units", n)
		}
		if !strings.HasSuffix(got, "</i>") || !strings.Contains(got, "…") || regexp.MustCompile(`&[a-z]*…|&[a-z]*\n`).MatchString(got) {
			t.Errorf("telegram cut badly: ...%s", got[len(got)-200:])
		}
	}
	// Numeric chats go as integers, usernames as strings; a topic adds message_thread_id.
	topic := testSecrets["telegram"]
	topic.ChatID, topic.TopicID = "@ops_alerts", 42
	if rq, _ = build("telegram", topic, &sample, id); !strings.Contains(string(rq.body), `"chat_id":"@ops_alerts"`) || !strings.Contains(string(rq.body), `"message_thread_id":42`) {
		t.Errorf("telegram topic: %s", rq.body)
	}
	for _, c := range []string{"-1001234567890", "-4012345678", "123456789", "@ops_alerts", "@abcd"} {
		if !telegramChatRe.MatchString(c) {
			t.Errorf("chat ID %q refused", c)
		}
	}
	for _, c := range []string{"", "0", "-0", "-", "007", "12345678901234567", "@abc", "@1abc", "@ops-alerts", "ops", "-100 123"} {
		if telegramChatRe.MatchString(c) {
			t.Errorf("chat ID %q accepted", c)
		}
	}
	for _, c := range []struct {
		typ  string
		code int
		perm bool
	}{{"pagerduty", 400, true}, {"pagerduty", 429, false}, {"ntfy", 401, true}, {"ntfy", 400, true}, {"slack", 400, false}} {
		if _, p := statusHint(c.typ, c.code); p != c.perm {
			t.Errorf("statusHint(%s, %d) permanent = %v", c.typ, c.code, p)
		}
	}
	for typ, key := range map[string]string{"pagerduty": "short", "telegram": "123:abc", "ntfy": "tk a"} {
		if checkSecret(typ, key) == "" {
			t.Errorf("%s secret %q accepted", typ, key)
		}
	}
	if checkSecret("telegram", testToken) != "" || checkSecret("telegram", "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11") != "" {
		t.Error("telegram token refused")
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
	replies []string // response bodies, consumed with codes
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
		if len(rc.replies) > 0 {
			_, _ = io.WriteString(w, rc.replies[0])
			rc.replies = rc.replies[1:]
		}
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
	// Switching the type never drops the stored secret silently: re-enter it or clear it.
	apiErr.Error.Fields = nil
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, admin, map[string]any{"name": "Hooks", "type": "alphorn"}, 422), &apiErr)
	if !strings.Contains(apiErr.Error.Fields["secret"], "type changed") {
		t.Fatalf("type change kept or dropped the secret: %+v", apiErr.Error.Fields)
	}
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, admin, map[string]any{"name": "Hooks", "type": "alphorn", "secret": ""}, 200), &u)
	if u.Channel.Type != "alphorn" || u.Channel.HasSecret {
		t.Fatalf("type change with cleared secret: %+v", u.Channel)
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

// Disabling a channel gives up what is still waiting; enabling it again sends no old alerts.
// TestWebhookHeaders: a Generic webhook's own headers are sent, sealed, listed by name only, and never
// follow the channel to another URL or type.
func TestWebhookHeaders(t *testing.T) {
	e := setup(t)
	o := e.org()
	b := base(o)
	for _, h := range []map[string]string{{"Host": "x"}, {"x-pulseward-event": "x"}, {"content-type": "x"}, {"A B": "x"}, {"X-A": "a\r\nX-B: b"},
		{"X-A": ""}, {"X-A": strings.Repeat("a", 4001)}, {"X-A": "1", "x-a": "2"}} {
		var apiErr struct{ Error kernel.APIError }
		_ = json.Unmarshal(e.want("POST", b+"/channels", o.owner, map[string]any{"name": "x", "type": "webhook", "url": "https://a.example/h", "headers": h}, 422), &apiErr)
		if apiErr.Error.Fields["headers"] == "" {
			t.Errorf("headers %v accepted: %+v", h, apiErr.Error)
		}
	}
	e.want("POST", b+"/channels", o.owner, map[string]any{"name": "x", "type": "slack", "url": "https://a.example/h", "headers": map[string]string{"X-A": "1"}}, 422)

	c := e.create(o, map[string]any{"name": "Agent", "type": "webhook", "url": "https://a.example/h", "headers": map[string]string{"authorization": "Bearer t0psecret", "X-Version": "1"}})
	if !slices.Equal(c.Headers, []string{"Authorization", "X-Version"}) {
		t.Fatalf("header names: %v", c.Headers)
	}
	if s := string(e.want("GET", b+"/channels/details", o.owner, nil, 200)) + e.aud.json(); strings.Contains(s, "t0psecret") {
		t.Fatalf("header value returned or audited: %s", s)
	}
	put := func(body map[string]any, code int) (r struct{ Channel channelJSON }) {
		t.Helper()
		body["name"] = "Agent"
		_ = json.Unmarshal(e.want("PUT", b+"/channels/"+c.ID, o.owner, body, code), &r)
		return r
	}
	put(map[string]any{"type": "webhook", "url": "https://b.example/h"}, 422)
	if r := put(map[string]any{"type": "webhook"}, 200); len(r.Channel.Headers) != 2 {
		t.Fatalf("headers not kept: %+v", r.Channel)
	}
	_ = e.m.Notify(context.Background(), o.Org, []string{c.ID}, sample.Notification)
	_ = e.m.deliverDue(context.Background())
	e.rc.mu.Lock()
	h, body := e.rc.headers[0], string(e.rc.bodies[0])
	e.rc.mu.Unlock()
	if h.Get("Authorization") != "Bearer t0psecret" || h.Get("X-Version") != "1" || h.Get("X-Pulseward-Event") == "" || !strings.Contains(body, `"text":"`) {
		t.Fatalf("sent %v %s", h, body)
	}
	put(map[string]any{"type": "slack"}, 200)
	if r := put(map[string]any{"type": "webhook"}, 200); len(r.Channel.Headers) != 0 {
		t.Fatalf("headers survived a type change: %+v", r.Channel)
	}
}

func TestDisabledChannelSendsNothing(t *testing.T) {
	e := setup(t)
	o := e.org()
	ctx := context.Background()
	in := map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in/x", "secret": "whsec_0123456789abcdef"}
	hook := e.create(o, in)
	if err := e.m.Notify(ctx, o.Org, []string{hook.ID}, sample.Notification); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		in["enabled"] = on
		e.want("PUT", "/api/v1/orgs/"+o.Slug+"/notify/channels/"+hook.ID, o.owner, in, 200)
		if err := e.m.deliverDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if s, le, _, _ := e.state(hook.ID); s != "failed" || le != "the channel was disabled" || e.rc.count() != 0 {
		t.Errorf("delivery: %s %q, %d sent", s, le, e.rc.count())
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

// TestVendorChannels: PagerDuty, ntfy and Telegram channels through the API and worker.
func TestVendorChannels(t *testing.T) {
	e := setup(t)
	o := e.org()
	ctx := context.Background()
	b := base(o)
	fieldErr := func(body map[string]any, field string) {
		t.Helper()
		var apiErr struct {
			Error struct{ Fields map[string]string }
		}
		_ = json.Unmarshal(e.want("POST", b+"/channels", o.owner, body, 422), &apiErr)
		if apiErr.Error.Fields[field] == "" {
			t.Errorf("%v: no %s error in %v", body, field, apiErr.Error.Fields)
		}
	}
	pdKey := "0123456789abcdef0123456789abcdef"
	fieldErr(map[string]any{"name": "x", "type": "pagerduty"}, "secret")
	fieldErr(map[string]any{"name": "x", "type": "pagerduty", "secret": "short"}, "secret")
	fieldErr(map[string]any{"name": "x", "type": "pagerduty", "secret": pdKey, "url": "https://evil.example"}, "url")
	fieldErr(map[string]any{"name": "x", "type": "pagerduty", "secret": pdKey, "region": "mars"}, "region")
	fieldErr(map[string]any{"name": "x", "type": "telegram", "secret": testToken}, "chatId")
	fieldErr(map[string]any{"name": "x", "type": "telegram", "secret": testToken, "chatId": "me; drop"}, "chatId")
	fieldErr(map[string]any{"name": "x", "type": "telegram", "secret": testToken, "chatId": "-100123", "topicId": -1}, "topicId")
	fieldErr(map[string]any{"name": "x", "type": "telegram", "secret": testToken, "chatId": "-100123", "region": "eu"}, "region")
	fieldErr(map[string]any{"name": "x", "type": "telegram", "secret": "nope", "chatId": "-100123"}, "secret")
	fieldErr(map[string]any{"name": "x", "type": "ntfy", "url": "https://ntfy.sh/"}, "url")
	fieldErr(map[string]any{"name": "x", "type": "ntfy", "url": "https://127.0.0.1/pw-alerts"}, "url")
	fieldErr(map[string]any{"name": "x", "type": "ntfy"}, "url")

	pd := e.create(o, map[string]any{"name": "PD", "type": "pagerduty", "secret": pdKey})
	nt := e.create(o, map[string]any{"name": "ntfy", "type": "ntfy", "url": "https://ntfy.example/pw-alerts", "secret": "tk_test0123"})
	tg := e.create(o, map[string]any{"name": "TG", "type": "telegram", "secret": testToken, "chatId": "-1001234567890", "topicId": 7})
	if pd.Host != "events.pagerduty.com" || pd.Region != "us" || !pd.HasSecret || nt.Host != "ntfy.example" ||
		tg.ChatID != "-1001234567890" || tg.TopicID != 7 || tg.Host != "api.telegram.org" || tg.Region != "" {
		t.Fatalf("created: %+v %+v %+v", pd, nt, tg)
	}
	// Credentials never appear in audit meta or any API response.
	secretsIn := func(s string) bool {
		return strings.Contains(s, pdKey) || strings.Contains(s, "AAHtest") || strings.Contains(s, "pw-alerts") || strings.Contains(s, "tk_test")
	}
	if a := e.aud.json(); secretsIn(a) {
		t.Fatalf("credential audited: %s", a)
	}
	details := string(e.want("GET", b+"/channels/details", o.owner, nil, 200))
	if secretsIn(details) || !strings.Contains(details, `"chatId":"-1001234567890"`) {
		t.Fatalf("details: %s", details)
	}
	// The list of names never carries chat IDs or regions.
	if l := string(e.want("GET", b+"/channels", o.owner, nil, 200)); strings.Contains(l, "-1001234567890") || strings.Contains(l, "region") {
		t.Fatalf("names list: %s", l)
	}
	// Update keeps key, chat and topic; topicId 0 removes the topic; a region change keeps the key.
	var u struct{ Channel channelJSON }
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+tg.ID, o.owner, map[string]any{"name": "TG ops", "type": "telegram"}, 200), &u)
	if u.Channel.ChatID != "-1001234567890" || u.Channel.TopicID != 7 || !u.Channel.HasSecret {
		t.Fatalf("telegram kept: %+v", u.Channel)
	}
	u.Channel = channelJSON{}
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+tg.ID, o.owner, map[string]any{"name": "TG", "type": "telegram", "topicId": 0}, 200), &u)
	if u.Channel.TopicID != 0 || u.Channel.ChatID == "" {
		t.Fatalf("telegram topic removed: %+v", u.Channel)
	}
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+pd.ID, o.owner, map[string]any{"name": "PD", "type": "pagerduty", "region": "eu"}, 200), &u)
	if u.Channel.Region != "eu" || u.Channel.Host != "events.eu.pagerduty.com" || !u.Channel.HasSecret {
		t.Fatalf("pagerduty region: %+v", u.Channel)
	}
	_ = json.Unmarshal(e.want("PUT", b+"/channels/"+pd.ID, o.owner, map[string]any{"name": "PD eu", "type": "pagerduty"}, 200), &u)
	if u.Channel.Region != "eu" {
		t.Fatalf("region not kept: %+v", u.Channel)
	}
	// Another type needs its own secret; a new ntfy server needs the token again.
	e.want("PUT", b+"/channels/"+pd.ID, o.owner, map[string]any{"name": "PD", "type": "telegram", "chatId": "-100123"}, 422)
	e.want("PUT", b+"/channels/"+nt.ID, o.owner, map[string]any{"name": "ntfy", "type": "ntfy", "url": "https://other.example/pw-alerts"}, 422)

	// Delivery: trigger and resolve with the same key, each to its API path.
	n := sample.Notification
	_ = e.m.Notify(ctx, o.Org, []string{pd.ID, nt.ID}, n)
	_ = e.m.deliverDue(ctx)
	r := n
	r.Severity = kernel.SeverityResolved
	_ = e.m.Notify(ctx, o.Org, []string{pd.ID}, r)
	_ = e.m.deliverDue(ctx)
	e.rc.mu.Lock()
	paths := e.rc.paths
	auth := map[string]bool{}
	for _, h := range e.rc.headers {
		auth[h.Get("Authorization")] = true
	}
	bodies := string(bytes.Join(e.rc.bodies, []byte("\n")))
	e.rc.mu.Unlock()
	if !slices.Contains(paths, "/v2/enqueue") || !slices.Contains(paths, "/") { // ntfy publishes to the server root
		t.Errorf("paths: %s", paths)
	}
	if !auth["Bearer tk_test0123"] || !strings.Contains(bodies, `"event_action":"resolve"`) || !strings.Contains(bodies, `"topic":"pw-alerts"`) {
		t.Errorf("auth %v bodies %s", auth, bodies)
	}
}

// TestTelegramDelivery: Telegram channels against a fake Bot API through the worker: the exact
// request, and every refusal mapped onto a fixed hint that never names the token or echoes
// Telegram's description.
func TestTelegramDelivery(t *testing.T) {
	e := setup(t)
	o := e.org()
	ctx := context.Background()
	tg := e.create(o, map[string]any{"name": "TG", "type": "telegram", "secret": testToken, "chatId": "-1001234567890", "topicId": 7})
	send := func(code int, reply string) (status, lastError string, attempts int, wait time.Duration) {
		t.Helper()
		e.rc.mu.Lock()
		e.rc.codes, e.rc.replies, e.rc.paths, e.rc.bodies = []int{code}, []string{reply}, nil, nil
		e.rc.mu.Unlock()
		// One still waiting for its retry would hold back the next about the same thing.
		if _, err := e.pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'failed' WHERE status = 'pending'`); err != nil {
			t.Fatal(err)
		}
		if err := e.m.Notify(ctx, o.Org, []string{tg.ID}, sample.Notification); err != nil {
			t.Fatal(err)
		}
		if err := e.m.deliverDue(ctx); err != nil {
			t.Fatal(err)
		}
		status, lastError, attempts, wait = e.state(tg.ID)
		if strings.Contains(lastError, "AAHtest") || strings.Contains(lastError, "-1001234567890") || strings.Contains(lastError, "Bad Request") {
			t.Errorf("last_error leaks: %s", lastError)
		}
		return
	}
	if s, _, _, _ := send(200, `{"ok":true,"result":{}}`); s != "sent" {
		t.Fatalf("status %s", s)
	}
	e.rc.mu.Lock()
	path, body := e.rc.paths[0], e.rc.bodies[0]
	header := e.rc.headers[len(e.rc.headers)-1]
	e.rc.mu.Unlock()
	if path != "/bot"+testToken+"/sendMessage" || header.Get("Content-Type") != "application/json" {
		t.Fatalf("request %s %v", path, header)
	}
	var got map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"chat_id": json.Number("-1001234567890"), "message_thread_id": json.Number("7"), "parse_mode": "HTML",
		"link_preview_options": map[string]any{"is_disabled": true},
		"text": "<b>🔴 [Web] New issue WEB-42: TypeError: a &lt; b &amp; c</b>\napp.js in run\n<b>Level:</b> error\n<b>Environment:</b> production\n" +
			"<b>Events:</b> 3\n<a href=\"https://pw.example/acme/errors/issues/WEB-42\">Open in Pulseward</a>\n<i>Pulseward · " + o.Org.Name + " · web · " + time.Now().UTC().Format("2006-01-02")}
	text, _ := got["text"].(string)
	wantText := want["text"].(string)
	delete(got, "text")
	delete(want, "text")
	if fmt.Sprint(got) != fmt.Sprint(want) || !strings.HasPrefix(text, wantText) || !strings.HasSuffix(text, " UTC</i>") {
		t.Fatalf("body %v\n%s", got, text)
	}
	for _, c := range []struct {
		code   int
		reply  string
		status string
		hint   string
	}{
		{400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, "failed", "check the chat ID"},
		{400, `{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`, "failed", "check the topic ID"},
		{400, `{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-1009876543210}}`, "failed", "new chat ID"},
		{400, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: -1001234567890"}`, "failed", "Telegram refused the message"},
		{401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`, "failed", "check the bot token"},
		{404, `{"ok":false,"error_code":404,"description":"Not Found"}`, "failed", "check the bot token"},
		{403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was kicked from the supergroup chat"}`, "failed", "removed from the chat"},
		{502, `<html>Bad Gateway</html>`, "pending", "HTTP 502"},
	} {
		s, le, at, _ := send(c.code, c.reply)
		if s != c.status || at != 1 || !strings.Contains(le, c.hint) {
			t.Errorf("HTTP %d %s: %s %q %d", c.code, c.reply, s, le, at)
		}
	}
	// 429 waits for Telegram's retry_after when it is longer than the backoff, never fails at once.
	if s, le, _, wait := send(429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 600","parameters":{"retry_after":600}}`); s != "pending" ||
		!strings.Contains(le, "rate limit") || wait < 590*time.Second || wait > 610*time.Second {
		t.Errorf("429: %s %q %v", s, le, wait)
	}
	if s, _, _, wait := send(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":3}}`); s != "pending" || wait < 25*time.Second || wait > 35*time.Second {
		t.Errorf("429 short: %s %v", s, wait)
	}
	// The channel test shows the same hint.
	e.rc.mu.Lock()
	e.rc.codes, e.rc.replies = []int{403}, []string{`{"ok":false,"description":"Forbidden: bot was blocked by the user"}`}
	e.rc.mu.Unlock()
	var tr struct {
		OK    bool
		Error string
	}
	_ = json.Unmarshal(e.want("POST", base(o)+"/channels/"+tg.ID+"/test", o.owner, nil, 200), &tr)
	if tr.OK || !strings.Contains(tr.Error, "blocked") || strings.Contains(tr.Error, "AAHtest") {
		t.Errorf("test: %+v", tr)
	}
}
