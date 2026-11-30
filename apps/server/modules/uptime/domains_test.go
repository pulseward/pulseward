// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/webui"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// fakeMail records mails; disabled until a test turns it on.
type fakeMail struct {
	mu      sync.Mutex
	enabled bool
	sent    []kernel.Mail
}

func (f *fakeMail) Enabled() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.enabled }
func (f *fakeMail) Send(_ context.Context, m kernel.Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeMail) take() []kernel.Mail {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.sent
	f.sent = nil
	return out
}

func TestCheckDomain(t *testing.T) {
	m := &Module{ownHost: "pw.example"}
	for in, want := range map[string]string{
		"Status.Example.com":          "status.example.com",
		"https://status.example.com/": "status.example.com",
		"status.example.com.":         "status.example.com",
		"":                            "",
		"xn--bcher-kva.example":       "xn--bcher-kva.example",
	} {
		d := in
		if msg := m.checkDomain(&d); msg != "" || d != want {
			t.Errorf("%q: %q %q", in, d, msg)
		}
	}
	for _, bad := range []string{"localhost", "10.0.0.1", "1.2.3.4", "a_b.example.com", "-x.example.com", "x..example.com", "pw.example",
		"status.example.com/path", "status.example.com:8443", strings.Repeat("a", 64) + ".example.com", "example.123"} {
		d := bad
		if m.checkDomain(&d) == "" {
			t.Errorf("%q accepted", bad)
		}
	}
}

func (e *env) page(p proj, body map[string]any) map[string]any {
	e.t.Helper()
	b := map[string]any{"project": p.slug, "slug": "pg-" + uniq(), "title": "Acme status", "published": true}
	for k, v := range body {
		b[k] = v
	}
	return e.must(201, "POST", p.api("/status-pages"), p.owner, b)["page"].(map[string]any)
}

func TestCustomDomains(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	domain := "status-" + uniq() + ".example.com"
	pg := e.page(p, map[string]any{"domain": "HTTPS://" + strings.ToUpper(domain) + "/"})
	if pg["domain"] != domain {
		t.Fatalf("domain not normalized: %v", pg["domain"])
	}
	// Validation, the instance's own host, uniqueness across organizations.
	for _, d := range []string{"not a host", "pw.example", strings.ToUpper(domain)} {
		code, b := e.do("POST", other.api("/status-pages"), other.owner, map[string]any{"project": "web", "slug": "o-" + uniq(), "title": "O", "domain": d})
		if code != 422 || !strings.Contains(string(b), `"domain"`) {
			t.Fatalf("domain %q: %d %s", d, code, b)
		}
	}

	// The proxy's on-demand TLS "ask".
	e.must(200, "GET", "/api/v1/uptime/public/domains/check?domain="+domain, "", nil)
	e.must(404, "GET", "/api/v1/uptime/public/domains/check?domain=unknown-"+uniq()+".example.com", "", nil)
	e.must(404, "GET", "/api/v1/uptime/public/domains/check?domain=", "", nil)

	// Host routing through internal/webui with the platform's claim.
	fsys := fstest.MapFS{
		"index.html":        {Data: []byte("<!doctype html><html><head><title>x</title></head><body></body></html>")},
		"favicon.svg":       {Data: []byte("<svg/>")},
		"assets/app-abc.js": {Data: []byte("js")},
		"prompts/uptime.md": {Data: []byte("p")},
	}
	h := webui.CustomHosts(e.h, fsys, e.mod.ClaimHost, false, slog.New(slog.DiscardHandler))
	get := func(host, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := get(domain+":443", "/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<meta name="pulseward-page" content="/status/`+pg["slug"].(string)+`">`) {
		t.Fatalf("root on the page domain: %d %s", rec.Code, rec.Body)
	}
	if rec := get(domain, "/api/v1/uptime/public/status-pages/"+pg["slug"].(string)); rec.Code != 200 {
		t.Fatalf("public API on the page domain: %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/api/v1/orgs", "/api/v1/auth/session", "/ingest/uptime/v1/heartbeat/x", "/api/v1/uptime/public/../../v1/orgs"} {
		if rec := get(domain, path); rec.Code != 404 {
			t.Errorf("%s on the page domain: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/login", "/" + p.org, "/status/other", "/prompts/uptime.md"} {
		if rec := get(domain, path); rec.Code != 302 || rec.Header().Get("Location") != "/" {
			t.Errorf("%s on the page domain: %d %v", path, rec.Code, rec.Header())
		}
	}
	// Unknown and own hosts reach the platform unchanged.
	if rec := get("pw.example", "/api/v1/uptime/public/status-pages/"+pg["slug"].(string)); rec.Code != 200 {
		t.Fatalf("own host: %d", rec.Code)
	}
	if rec := get("other-"+uniq()+".example.com", "/api/v1/orgs"); rec.Code != 401 {
		t.Fatalf("unknown host: %d", rec.Code)
	}

	// A changed domain applies at once on this instance (cache reset).
	id := pg["id"].(string)
	e.must(200, "PUT", p.api("/status-pages/"+id), p.owner, map[string]any{"slug": pg["slug"], "title": "Acme status", "published": true, "domain": ""})
	if rec := get(domain, "/"); strings.Contains(rec.Body.String(), "pulseward-page") {
		t.Fatal("old domain still claimed")
	}
	e.must(404, "GET", "/api/v1/uptime/public/domains/check?domain="+domain, "", nil)
	// Another organization can now take it; the first one cannot probe or read the other's page.
	opg := e.page(other, map[string]any{"domain": domain})
	e.must(404, "POST", p.api("/status-pages/"+opg["id"].(string)+"/domain-check"), p.owner, nil)
	e.must(404, "GET", p.api("/status-pages/"+opg["id"].(string)), p.owner, nil)
}

func TestDomainCheck(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	pg := e.page(p, nil)
	id := pg["id"].(string)
	e.must(422, "POST", p.api("/status-pages/"+id+"/domain-check"), p.owner, nil)
	// A local server standing in for the domain: it answers the marker over HTTP only.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/uptime/public/domains/marker" {
			_, _ = io.WriteString(w, e.mod.marker)
		}
	}))
	defer srv.Close()
	ok, msg := e.mod.probeDomain(context.Background(), strings.TrimPrefix(srv.URL, "http://"))
	if ok || !strings.Contains(msg, "over HTTP, but HTTPS failed") {
		t.Fatalf("http only: %v %s", ok, msg)
	}
	tls := httptest.NewTLSServer(srv.Config.Handler)
	defer tls.Close()
	ok, msg = e.mod.probeDomain(context.Background(), strings.TrimPrefix(tls.URL, "https://"))
	if ok || !strings.Contains(msg, "not reachable") { // self-signed certificate
		t.Fatalf("bad certificate: %v %s", ok, msg)
	}
}

var tokenRe = regexp.MustCompile(`\?(confirm|unsubscribe)=([A-Za-z0-9._-]+)`)

func token(t *testing.T, m kernel.Mail, kind string) string {
	t.Helper()
	for _, x := range tokenRe.FindAllStringSubmatch(m.Text, -1) {
		if x[1] == kind {
			return x[2]
		}
	}
	t.Fatalf("no %s link in %q", kind, m.Text)
	return ""
}

func TestSubscribers(t *testing.T) {
	e := newEnv(t)
	mails := e.mod.deps.Mail.(*fakeMail)
	p, other := e.project(), e.project()
	pg := e.page(p, nil)
	id, slug := pg["id"].(string), pg["slug"].(string)
	sub := "/api/v1/uptime/public/status-pages/" + slug + "/subscribe"
	took := func() []kernel.Mail { e.mod.wg.Wait(); return mails.take() } // confirmation mails go out in the background

	// Without mail on the instance the page offers nothing.
	e.must(404, "POST", sub, "", map[string]string{"email": "a@example.com"})
	mails.mu.Lock()
	mails.enabled = true
	mails.mu.Unlock()
	if pub := e.must(200, "GET", "/api/v1/uptime/public/status-pages/"+slug, "", nil); pub["subscribe"] != true {
		t.Fatalf("subscribe flag: %v", pub["subscribe"])
	}
	e.must(422, "POST", sub, "", map[string]string{"email": "not an email"})

	// Double opt-in; asking again answers the same and resends while unconfirmed.
	e.must(202, "POST", sub, "", map[string]string{"email": "Reader@Example.com"})
	m := took()
	if len(m) != 1 || m[0].To[0] != "reader@example.com" || !strings.Contains(m[0].Text, "https://pw.example/status/"+slug+"?confirm=") {
		t.Fatalf("confirmation: %+v", m)
	}
	e.must(202, "POST", sub, "", map[string]string{"email": "reader@example.com"})
	confirm := token(t, took()[0], "confirm")
	e.must(404, "POST", "/api/v1/uptime/public/status-subscriptions/confirm", "", map[string]string{"token": confirm + "x"})
	e.must(404, "POST", "/api/v1/uptime/public/status-subscriptions/unsubscribe", "", map[string]string{"token": confirm}) // wrong kind
	if r := e.must(200, "POST", "/api/v1/uptime/public/status-subscriptions/confirm", "", map[string]string{"token": confirm}); r["title"] != "Acme status" {
		t.Fatalf("confirm: %v", r)
	}
	e.must(202, "POST", sub, "", map[string]string{"email": "reader@example.com"}) // confirmed: same answer, no mail
	if m := took(); len(m) != 0 {
		t.Fatalf("mail to a confirmed subscriber: %+v", m)
	}
	// Per-IP limit (5 per hour; 3 used above).
	e.must(202, "POST", sub, "", map[string]string{"email": "x@example.com"})
	e.must(202, "POST", sub, "", map[string]string{"email": "y@example.com"})
	e.must(429, "POST", sub, "", map[string]string{"email": "z@example.com"})
	took()

	// Dashboard: count and list for page managers only, never for other organizations.
	if got := e.must(200, "GET", p.api("/status-pages/"+id), p.owner, nil)["page"].(map[string]any)["subscribers"]; got != float64(1) {
		t.Fatalf("subscriber count: %v", got)
	}
	viewer := e.member(p, "viewer")
	e.must(404, "GET", p.api("/status-pages/"+id+"/subscribers"), viewer, nil)
	e.must(404, "GET", other.api("/status-pages/"+id+"/subscribers"), other.owner, nil)
	list := e.must(200, "GET", p.api("/status-pages/"+id+"/subscribers"), p.owner, nil)["subscribers"].([]any)
	if len(list) != 3 {
		t.Fatalf("subscribers: %v", list)
	}

	// A post mails confirmed subscribers, each with an unsubscribe link.
	post := e.must(201, "POST", p.api("/status-pages/"+id+"/posts"), p.owner, map[string]any{"title": "API errors", "impact": "major",
		"status": "investigating", "body": "Looking into it."})["post"].(map[string]any)
	e.mod.wg.Wait()
	m = took()
	if len(m) != 1 || m[0].To[0] != "reader@example.com" || !strings.Contains(m[0].Subject, "API errors: Investigating") || !strings.Contains(m[0].Text, "Looking into it.") {
		t.Fatalf("post mail: %+v", m)
	}
	unsub := token(t, m[0], "unsubscribe")
	if m[0].Unsubscribe != "https://pw.example/api/v1/uptime/public/status-subscriptions/one-click/"+unsub {
		t.Fatalf("List-Unsubscribe URL: %q", m[0].Unsubscribe)
	}
	e.must(201, "POST", p.api("/status-pages/"+id+"/posts/"+post["id"].(string)+"/updates"), p.owner, map[string]any{"status": "resolved", "body": "Fixed."})
	e.mod.wg.Wait()
	if m := took(); len(m) != 1 || !strings.Contains(m[0].Subject, "Resolved") {
		t.Fatalf("update mail: %+v", m)
	}
	// Posts and updates mail at most pageMailsPerHour times per page and hour; beyond it the
	// update is still saved.
	for i := 3; i <= pageMailsPerHour; i++ {
		e.must(201, "POST", p.api("/status-pages/"+id+"/posts/"+post["id"].(string)+"/updates"), p.owner, map[string]any{"status": "update", "body": "More."})
	}
	if m := took(); len(m) != pageMailsPerHour-2 {
		t.Fatalf("mails up to the limit: %d", len(m))
	}
	saved := e.must(201, "POST", p.api("/status-pages/"+id+"/posts/"+post["id"].(string)+"/updates"), p.owner, map[string]any{"status": "update", "body": "Over the limit."})
	if m := took(); len(m) != 0 || !strings.Contains(fmt.Sprint(saved), "Over the limit.") {
		t.Fatalf("over the limit: mails %+v, post %v", m, saved)
	}

	// Feed.
	code, b := e.do("GET", "/api/v1/uptime/public/status-pages/"+slug+"/feed.atom", "", nil)
	if code != 200 || !strings.Contains(string(b), "<title>API errors</title>") || !strings.Contains(string(b), "Fixed.") {
		t.Fatalf("feed: %d %s", code, b)
	}

	// Unsubscribe (twice: same answer); removal by a manager is audited without the email.
	e.must(200, "POST", "/api/v1/uptime/public/status-subscriptions/unsubscribe", "", map[string]string{"token": unsub})
	e.must(200, "POST", "/api/v1/uptime/public/status-subscriptions/unsubscribe", "", map[string]string{"token": unsub})
	list = e.must(200, "GET", p.api("/status-pages/"+id+"/subscribers"), p.owner, nil)["subscribers"].([]any)
	if len(list) != 2 {
		t.Fatalf("after unsubscribe: %v", list)
	}
	sid := list[0].(map[string]any)["id"].(string)
	e.must(404, "DELETE", other.api("/status-pages/"+id+"/subscribers/"+sid), other.owner, nil)
	e.must(204, "DELETE", p.api("/status-pages/"+id+"/subscribers/"+sid), p.owner, nil)
	if !strings.Contains(strings.Join(e.audit.actions, " "), "uptime.status_subscriber.removed") {
		t.Fatalf("audit: %v", e.audit.actions)
	}
}

func TestStatusMails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mails := e.mod.deps.Mail.(*fakeMail)
	mails.mu.Lock()
	mails.enabled = true
	mails.mu.Unlock()
	p := e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Site", "type": "http",
		"config": map[string]any{"url": "https://example.com"}})["monitor"].(map[string]any)["id"].(string)
	pg := e.page(p, map[string]any{"monitors": []map[string]string{{"monitorId": mon, "displayName": "Website"}}})
	// The test database is shared: subscribers of earlier runs' pages would get mails too.
	if _, err := e.pool.Exec(ctx, `DELETE FROM uptime.status_subscribers`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.status_subscribers (page_id, email, confirmed_at) VALUES ($1, 'r@example.com', now())`, pg["id"]); err != nil {
		t.Fatal(err)
	}
	setStatus := func(s string) {
		if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET status = $2 WHERE id = $1`, mon, s); err != nil {
			t.Fatal(err)
		}
	}
	round := func() []kernel.Mail {
		if err := e.mod.statusMails(ctx); err != nil {
			t.Fatal(err)
		}
		e.mod.wg.Wait()
		return mails.take()
	}
	setStatus("up")
	if m := round(); len(m) != 0 {
		t.Fatalf("baseline mailed: %+v", m)
	}
	setStatus("down")
	if m := round(); len(m) != 1 || !strings.Contains(m[0].Subject, "Major outage") || !strings.Contains(m[0].Text, "unsubscribe=") {
		t.Fatalf("outage: %+v", m)
	}
	setStatus("up")
	if m := round(); len(m) != 1 || !strings.Contains(m[0].Subject, "All systems operational") {
		t.Fatalf("recovery: %+v", m)
	}
	setStatus("degraded") // within the gap: throttled, mailed once the gap has passed
	if m := round(); len(m) != 0 {
		t.Fatalf("not throttled: %+v", m)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.status_pages SET mail_status_at = now() - interval '1 hour' WHERE id = $1`, pg["id"]); err != nil {
		t.Fatal(err)
	}
	if m := round(); len(m) != 1 || !strings.Contains(m[0].Subject, "Degraded") {
		t.Fatalf("after the gap: %+v", m)
	}
}

// oneClick posts like a mail client does for RFC 8058: a form body, no session, no CSRF header.
func (e *env) oneClick(h http.Handler, host, url, body string) int {
	e.t.Helper()
	req := httptest.NewRequest("POST", url, strings.NewReader(body))
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestSubscriberCapsAndOneClick(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mails := e.mod.deps.Mail.(*fakeMail)
	mails.mu.Lock()
	mails.enabled = true
	mails.mu.Unlock()
	e.mod.subIP = newWindowLimit(1000, time.Hour) // the cap below holds whatever the source IP
	p := e.project()
	domain := "status-" + uniq() + ".example.com"
	a, b := e.page(p, map[string]any{"domain": domain}), e.page(p, nil)
	subscribe := func(pg map[string]any, email string) int {
		e.must(202, "POST", "/api/v1/uptime/public/status-pages/"+pg["slug"].(string)+"/subscribe", "", map[string]string{"email": email})
		e.mod.wg.Wait()
		return len(mails.take())
	}
	victim := "victim-" + uniq() + "@example.com"
	// At most 3 confirmation mails per address and day, across pages; the answer stays 202.
	if n := subscribe(a, victim) + subscribe(a, victim) + subscribe(b, victim); n != 3 {
		t.Fatalf("first three: %d mails", n)
	}
	if n := subscribe(a, victim) + subscribe(b, victim); n != 0 {
		t.Fatalf("over the cap: %d mails", n)
	}
	// A day later the address may get mails again.
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.status_subscribers SET confirm_window = now() - interval '25 hours' WHERE email = $1`, victim); err != nil {
		t.Fatal(err)
	}
	if n := subscribe(a, victim); n != 1 {
		t.Fatalf("next day: %d mails", n)
	}

	// Confirmed subscribers of a domain page get the one-click URL on the page's domain.
	var sid string
	if err := e.pool.QueryRow(ctx, `UPDATE uptime.status_subscribers SET confirmed_at = now() WHERE email = $1 AND page_id = $2 RETURNING id::text`,
		victim, a["id"]).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	if n := subscribe(a, victim); n != 0 { // confirmed: same answer, no mail
		t.Fatalf("confirmed: %d mails", n)
	}
	e.must(201, "POST", p.api("/status-pages/"+a["id"].(string)+"/posts"), p.owner, map[string]any{"title": "Down", "impact": "major", "status": "investigating", "body": "x"})
	e.mod.wg.Wait()
	m := mails.take()
	prefix := "https://" + domain + "/api/v1/uptime/public/status-subscriptions/one-click/"
	if len(m) != 1 || !strings.HasPrefix(m[0].Unsubscribe, prefix) {
		t.Fatalf("post mail: %+v", m)
	}
	path := strings.TrimPrefix(m[0].Unsubscribe, "https://"+domain)

	// One click, reached through the page's custom domain like a mail client would.
	h := webui.CustomHosts(e.h, fstest.MapFS{"index.html": {Data: []byte("<html><head></head></html>")}}, e.mod.ClaimHost, false, slog.New(slog.DiscardHandler))
	if code := e.oneClick(h, domain, path, "List-Unsubscribe=One-Click"); code != 200 {
		t.Fatalf("one click: %d", code)
	}
	if code := e.oneClick(h, domain, path, "List-Unsubscribe=One-Click"); code != 200 {
		t.Fatalf("one click again: %d", code)
	}
	if code := e.oneClick(h, domain, path, "x=y"); code != 400 {
		t.Fatalf("without the one-click body: %d", code)
	}
	if code := e.oneClick(h, domain, path+"x", "List-Unsubscribe=One-Click"); code != 404 {
		t.Fatalf("forged token: %d", code)
	}
	var n int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM uptime.status_subscribers WHERE id = $1`, sid).Scan(&n)
	if n != 0 {
		t.Fatal("still subscribed")
	}
}

func TestStatusMailBaselineWithoutSubscribers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mails := e.mod.deps.Mail.(*fakeMail)
	mails.mu.Lock()
	mails.enabled = true
	mails.mu.Unlock()
	p := e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Site", "type": "http",
		"config": map[string]any{"url": "https://example.com"}})["monitor"].(map[string]any)["id"].(string)
	pg := e.page(p, map[string]any{"monitors": []map[string]string{{"monitorId": mon, "displayName": "Website"}}})
	set := func(s string) {
		if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET status = $2 WHERE id = $1`, mon, s); err != nil {
			t.Fatal(err)
		}
		if err := e.mod.statusMails(ctx); err != nil {
			t.Fatal(err)
		}
		e.mod.wg.Wait()
	}
	set("up")
	set("down") // no subscribers yet: recorded, not mailed
	var st string
	_ = e.pool.QueryRow(ctx, `SELECT mail_status FROM uptime.status_pages WHERE id = $1`, pg["id"]).Scan(&st)
	if st != "major_outage" {
		t.Fatalf("mail_status without subscribers: %q", st)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.status_subscribers (page_id, email, confirmed_at) VALUES ($1, 'first@example.com', now())`, pg["id"]); err != nil {
		t.Fatal(err)
	}
	mails.take()
	set("down") // the first subscriber gets nothing about the old change
	for _, m := range mails.take() {
		if m.To[0] == "first@example.com" {
			t.Fatalf("old change mailed: %+v", m)
		}
	}
	set("up")
	var got bool
	for _, m := range mails.take() {
		got = got || (m.To[0] == "first@example.com" && strings.Contains(m.Subject, "All systems operational"))
	}
	if !got {
		t.Fatal("recovery not mailed")
	}
}

func TestIncidentHistory(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, other := e.project(), e.project()
	domain := "status-" + uniq() + ".example.com"
	pg := e.page(p, map[string]any{"domain": domain})
	id, slug := pg["id"].(string), pg["slug"].(string)
	for i := range 25 {
		if _, err := e.pool.Exec(ctx, `WITH p AS (INSERT INTO uptime.status_posts (page_id, title, impact, created_at, resolved_at)
			VALUES ($1, $2, 'minor', now() - make_interval(days => $3), now() - make_interval(days => $3)) RETURNING id)
			INSERT INTO uptime.status_post_updates (post_id, status, body) SELECT id, 'resolved', 'Fixed.' FROM p`, id, fmt.Sprintf("Old %02d", i), 30+i); err != nil {
			t.Fatal(err)
		}
	}
	// The page itself shows only the recent ones; the history has all of them, 20 per page.
	if posts := e.must(200, "GET", "/api/v1/uptime/public/status-pages/"+slug, "", nil)["posts"].([]any); len(posts) != 0 {
		t.Fatalf("page posts: %d", len(posts))
	}
	hist := "/api/v1/uptime/public/status-pages/" + slug + "/history"
	first := e.must(200, "GET", hist, "", nil)
	if first["title"] != "Acme status" || len(first["posts"].([]any)) != 20 || first["nextCursor"] == nil ||
		first["posts"].([]any)[0].(map[string]any)["title"] != "Old 00" {
		t.Fatalf("history page 1: %v", first)
	}
	second := e.must(200, "GET", hist+"?before="+url.QueryEscape(first["nextCursor"].(string)), "", nil)
	if posts := second["posts"].([]any); len(posts) != 5 || second["nextCursor"] != nil || posts[4].(map[string]any)["title"] != "Old 24" {
		t.Fatalf("history page 2: %v", second)
	}
	e.must(422, "GET", hist+"?before=nope", "", nil)
	// The editor pages through them too, only in the page's organization.
	if l := e.must(200, "GET", p.api("/status-pages/"+id+"/posts"), p.owner, nil); len(l["posts"].([]any)) != 20 {
		t.Fatalf("editor posts: %v", l)
	}
	e.must(404, "GET", other.api("/status-pages/"+id+"/posts"), other.owner, nil)
	// Unpublished: gone.
	e.must(200, "PUT", p.api("/status-pages/"+id), p.owner, map[string]any{"slug": slug, "title": "Acme status", "published": false, "domain": domain})
	e.must(404, "GET", hist, "", nil)
	// On the custom domain /history renders the page like "/".
	h := webui.CustomHosts(e.h, fstest.MapFS{"index.html": {Data: []byte("<html><head></head></html>")}}, e.mod.ClaimHost, false, slog.New(slog.DiscardHandler))
	req := httptest.NewRequest("GET", "/history", nil)
	req.Host = domain
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `content="/status/`+slug+`"`) {
		t.Fatalf("/history on the domain: %d %s", rec.Code, rec.Body)
	}
}

func TestPostEditsAndMaintenanceMail(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mails := e.mod.deps.Mail.(*fakeMail)
	mails.mu.Lock()
	mails.enabled = true
	mails.mu.Unlock()
	p, other := e.project(), e.project()
	mon := e.create(p, map[string]any{"name": "Site", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 443}})["id"].(string)
	pg := e.page(p, map[string]any{"monitors": []map[string]string{{"monitorId": mon, "displayName": "Website"}}})
	if _, err := e.pool.Exec(ctx, `DELETE FROM uptime.status_subscribers`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.status_subscribers (page_id, email, confirmed_at) VALUES ($1, 'r@example.com', now())`, pg["id"]); err != nil {
		t.Fatal(err)
	}
	// Editing a post and an update: corrected in place, audited, nobody mailed.
	base := p.api("/status-pages/" + pg["id"].(string) + "/posts")
	post := e.must(201, "POST", base, p.owner, map[string]any{"title": "Slow", "impact": "minor", "status": "investigating", "body": "Lookng into it."})["post"].(map[string]any)
	e.mod.wg.Wait()
	mails.take()
	upd := post["updates"].([]any)[0].(map[string]any)["id"].(string)
	edited := e.must(200, "PUT", base+"/"+post["id"].(string), p.owner, map[string]any{"title": "Slow checkout", "impact": "major"})["post"].(map[string]any)
	if edited["title"] != "Slow checkout" || edited["impact"] != "major" {
		t.Fatalf("edit post: %v", edited)
	}
	edited = e.must(200, "PUT", base+"/"+post["id"].(string)+"/updates/"+upd, p.owner, map[string]any{"body": "Looking into it."})["post"].(map[string]any)
	if edited["updates"].([]any)[0].(map[string]any)["body"] != "Looking into it." {
		t.Fatalf("edit update: %v", edited)
	}
	e.must(422, "PUT", base+"/"+post["id"].(string)+"/updates/"+upd, p.owner, map[string]any{"body": " "})
	e.must(404, "PUT", other.api("/status-pages/"+pg["id"].(string)+"/posts/"+post["id"].(string)), other.owner, map[string]any{"title": "x", "impact": "none"})
	e.mod.wg.Wait()
	if m := mails.take(); len(m) != 0 || !strings.Contains(strings.Join(e.audit.actions, " "), "uptime.status_post_update.edited") {
		t.Fatalf("edits mailed (%d) or not audited: %v", len(m), e.audit.actions)
	}
	// A new scheduled window of a shown monitor is announced; one of another monitor is not.
	start := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Minute)
	e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "DB upgrade", "mode": "once",
		"startsAt": start, "endsAt": start.Add(time.Hour), "monitorIds": []string{mon}})
	e.mod.wg.Wait()
	if m := mails.take(); len(m) != 1 || !strings.Contains(m[0].Subject, "Scheduled maintenance: DB upgrade") || !strings.Contains(m[0].Text, "Ends: ") {
		t.Fatalf("maintenance mail: %+v", m)
	}
	lone := e.create(p, map[string]any{"name": "Other", "type": "tcp", "config": map[string]any{"host": "example.com", "port": 80}})["id"].(string)
	e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Other", "mode": "once",
		"startsAt": start, "endsAt": start.Add(time.Hour), "monitorIds": []string{lone}})
	e.mod.wg.Wait()
	if m := mails.take(); len(m) != 0 {
		t.Fatalf("unrelated window mailed: %+v", m)
	}
	// A window naming the shown monitor's group covers it; a window already over mails nothing.
	grp := e.create(p, map[string]any{"name": "G", "type": "group"})["id"].(string)
	e.must(200, "PUT", p.api("/monitors/"+mon), p.owner, map[string]any{"name": "Site", "type": "tcp", "parentId": grp, "config": map[string]any{"host": "example.com", "port": 443}})
	e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Group work", "mode": "once",
		"startsAt": start, "endsAt": start.Add(time.Hour), "monitorIds": []string{grp}})
	past := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Minute)
	e.must(201, "POST", p.api("/maintenance"), p.owner, map[string]any{"project": "web", "title": "Done", "mode": "once",
		"startsAt": past, "endsAt": past.Add(time.Hour), "monitorIds": []string{mon}})
	e.mod.wg.Wait()
	if m := mails.take(); len(m) != 1 || !strings.Contains(m[0].Subject, "Group work") {
		t.Fatalf("group or past window mail: %+v", m)
	}
}
