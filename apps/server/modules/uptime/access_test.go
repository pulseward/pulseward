// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// visit is a public request with a cookie and, unless user is "", a session.
func (e *env) visit(method, path, user, cookie string, body any) *http.Response {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("X-Requested-With", "pulseward")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: unlockCookie, Value: cookie})
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Result()
}

// Every public route of a page that is not public refuses the visitor before it shows anything.
func TestPrivatePages(t *testing.T) {
	e := newEnv(t)
	mails := e.mod.deps.Mail.(*fakeMail)
	mails.enabled = true
	p, other := e.project(), e.project()
	create := func(extra map[string]any) (id, base string) {
		body := map[string]any{"project": "web", "slug": "s-" + uniq(), "title": "Private title", "published": true, "monitors": []any{}}
		for k, v := range extra {
			body[k] = v
		}
		pg := e.must(201, "POST", p.api("/status-pages"), p.owner, body)["page"].(map[string]any)
		if s, _ := json.Marshal(pg); strings.Contains(string(s), "argon2") || strings.Contains(string(s), "correct horse") {
			t.Fatalf("the page shows its password: %s", s)
		}
		return pg["id"].(string), "/api/v1/uptime/public/status-pages/" + pg["slug"].(string)
	}
	routes := []struct{ method, path string }{{"GET", ""}, {"GET", "/history"}, {"GET", "/feed.atom"}, {"POST", "/subscribe"}}
	check := func(what, base, user, cookie string, want int, code string) {
		t.Helper()
		for _, r := range routes {
			if want != 403 && r.method == "POST" { // 200: tested below; members pages refuse it before looking at the session
				continue
			}
			res := e.visit(r.method, base+r.path, user, cookie, map[string]string{"email": "a@example.com"})
			var b bytes.Buffer
			_, _ = b.ReadFrom(res.Body)
			if res.StatusCode != want || (code != "" && !strings.Contains(b.String(), code)) {
				t.Errorf("%s: %s %s: %d %s", what, r.method, r.path, res.StatusCode, b.String())
			}
			if want != 200 && strings.Contains(b.String(), "Private title") {
				t.Errorf("%s: %s names the page: %s", what, r.path, b.String())
			}
			if cc := res.Header.Get("Cache-Control"); cc != "private, no-store" {
				t.Errorf("%s: %s Cache-Control %q", what, r.path, cc)
			}
		}
	}

	// Password.
	invalid := func(extra map[string]any, field string) {
		t.Helper()
		body := map[string]any{"project": "web", "slug": "s-" + uniq(), "title": "T"}
		for k, v := range extra {
			body[k] = v
		}
		if code, b := e.do("POST", p.api("/status-pages"), p.owner, body); code != 422 || !strings.Contains(string(b), `"`+field+`"`) {
			t.Errorf("%v: %d %s", extra, code, b)
		}
	}
	invalid(map[string]any{"access": "password"}, "password")
	invalid(map[string]any{"access": "password", "password": "short"}, "password")
	invalid(map[string]any{"password": "correct horse"}, "password")
	invalid(map[string]any{"access": "secret"}, "access")
	invalid(map[string]any{"access": "members", "domain": "s.example.com"}, "domain")
	invalid(map[string]any{"access": "members", "subscriptions": true}, "subscriptions")

	id, base := create(map[string]any{"access": "password", "password": "correct horse"})
	_, otherBase := create(map[string]any{"access": "password", "password": "correct horse"})
	check("no cookie", base, "", "", 403, "password_required")
	check("owner without the password", base, p.owner, "", 403, "password_required")
	if res := e.visit("POST", base+"/unlock", "", "", map[string]string{"password": "wrong horse"}); res.StatusCode != 422 || len(res.Cookies()) != 0 {
		t.Fatalf("wrong password: %d", res.StatusCode)
	}
	unlock := func(base, pw string) string {
		t.Helper()
		res := e.visit("POST", base+"/unlock", "", "", map[string]string{"password": pw})
		if res.StatusCode != 204 || len(res.Cookies()) != 1 {
			t.Fatalf("unlock: %d", res.StatusCode)
		}
		c := res.Cookies()[0]
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != base {
			t.Fatalf("cookie %+v", c)
		}
		return c.Value
	}
	cookie := unlock(base, "correct horse")
	check("unlocked", base, "", cookie, 200, "Private title")
	check("another page's cookie", otherBase, "", cookie, 403, "password_required")
	if res := e.visit("POST", base+"/subscribe", "", cookie, map[string]string{"email": "a@example.com"}); res.StatusCode != 202 {
		t.Errorf("subscribe after unlocking: %d", res.StatusCode)
	}
	e.mod.wg.Wait()

	// A save without access and password keeps both; a new password locks everyone out.
	put := func(id string, extra map[string]any) {
		t.Helper()
		pg := e.must(200, "GET", p.api("/status-pages/"+id), p.owner, nil)["page"].(map[string]any)
		body := map[string]any{"slug": pg["slug"], "title": pg["title"], "published": true, "monitors": []any{}}
		for k, v := range extra {
			body[k] = v
		}
		e.must(200, "PUT", p.api("/status-pages/"+id), p.owner, body)
	}
	put(id, nil)
	check("saved unchanged", base, "", cookie, 200, "Private title")
	put(id, map[string]any{"password": "another horse"})
	check("new password", base, "", cookie, 403, "password_required")
	if b, _ := json.Marshal(e.audit.last); strings.Contains(string(b), "horse") || !strings.Contains(string(b), `"passwordChanged":true`) {
		t.Errorf("audit: %s", b)
	}
	put(id, map[string]any{"access": "public"})
	if res := e.visit("GET", base, "", "", nil); res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Cache-Control"), "public") {
		t.Errorf("public again: %d %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	if res := e.visit("POST", base+"/unlock", "", "", map[string]string{"password": "another horse"}); res.StatusCode != 404 {
		t.Errorf("unlock of a public page: %d", res.StatusCode)
	}

	// Members: a session that may see Uptime in the page's project, nobody else.
	id, base = create(map[string]any{"access": "members"})
	check("signed out", base, "", "", 403, "sign_in_required")
	check("another org's owner", base, other.owner, "", 404, "")
	check("viewer", base, e.member(p, "viewer"), "", 200, "Private title")
	if pg := e.must(200, "GET", p.api("/status-pages/"+id), p.owner, nil)["page"].(map[string]any); pg["subscriptions"] != false {
		t.Error("a members page takes subscriptions")
	}

	// Attempts are limited per page and IP.
	last := 0
	for range unlocksPerIP + 1 {
		last = e.visit("POST", otherBase+"/unlock", "", "", map[string]string{"password": strings.Repeat("x", maxPagePass+1)}).StatusCode
	}
	if last != 429 {
		t.Errorf("attempt %d: %d", unlocksPerIP+1, last)
	}
}

// Many addresses together get unlocksPerPage attempts; an unlocked visitor is not affected.
func TestUnlockLimitPerPage(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	pg := e.must(201, "POST", p.api("/status-pages"), p.owner, map[string]any{"project": "web", "slug": "s-" + uniq(), "title": "T", "published": true,
		"monitors": []any{}, "access": "password", "password": "correct horse"})["page"].(map[string]any)
	base := "/api/v1/uptime/public/status-pages/" + pg["slug"].(string)
	right := map[string]string{"password": "correct horse"}
	cookie := e.visit("POST", base+"/unlock", "", "", right).Cookies()[0].Value
	for range unlocksPerPage {
		e.mod.unlockAll.allow(pg["id"].(string), time.Now())
	}
	if res := e.visit("POST", base+"/unlock", "", "", right); res.StatusCode != 429 || res.Header.Get("Retry-After") == "" {
		t.Errorf("beyond the page limit: %d", res.StatusCode)
	}
	if res := e.visit("GET", base, "", cookie, nil); res.StatusCode != 200 {
		t.Errorf("unlocked visitor: %d", res.StatusCode)
	}
}

func TestUnlockToken(t *testing.T) {
	m := &Module{sealer: sealer{key: []byte("k")}}
	now := time.Now()
	tok := m.unlockToken("a", "h", now.Add(time.Hour))
	_, sig, _ := strings.Cut(tok, ".")
	for _, c := range []struct {
		name, token, id, hash string
		at                    time.Time
		want                  bool
	}{
		{"valid", tok, "a", "h", now, true},
		{"expired", tok, "a", "h", now.Add(2 * time.Hour), false},
		{"other page", tok, "b", "h", now, false},
		{"other password", tok, "a", "h2", now, false},
		{"longer expiry", "99999999999." + sig, "a", "h", now, false},
		{"garbage", "x", "a", "h", now, false},
		{"empty", "", "a", "h", now, false},
	} {
		if got := m.unlocked(c.token, c.id, c.hash, c.at); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if (&Module{}).unlocked(tok, "a", "h", now) {
		t.Error("unlocked without a secret key")
	}
}
