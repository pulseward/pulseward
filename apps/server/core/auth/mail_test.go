// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// waitMail waits for the n-th mail (forgotPassword sends after responding).
func (e *env) waitMail(n int) []kernel.Mail {
	e.t.Helper()
	for range 100 {
		if got := e.mail.all(); len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("mail %d not sent: %d", n, len(e.mail.all()))
	return nil
}

var resetLinkRe = regexp.MustCompile(`/reset-password/([A-Za-z0-9_-]+)`)

func TestForgotPassword(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) {
		c.Providers = []ProviderConfig{{ID: "github", Label: "GitHub", AuthURL: "https://gh.example/a", TokenURL: "https://gh.example/t", ClientID: "x", ClientSecret: "y"}}
	})
	admin := e.setupAdmin()
	anon := e.client()
	body := map[string]string{"email": "Admin@example.com"}

	// Without SMTP: not offered.
	anon.must(200, `"passwordReset":false`, "GET", "/api/v1/auth/providers", nil)
	anon.must(404, "mail_disabled", "POST", "/api/v1/auth/forgot-password", body)
	e.mail.mu.Lock()
	e.mail.enabled = true
	e.mail.mu.Unlock()
	anon.must(200, `"passwordReset":true`, "GET", "/api/v1/auth/providers", nil)
	noCSRF := e.client()
	noCSRF.xrw = false
	noCSRF.must(403, "csrf", "POST", "/api/v1/auth/forgot-password", body)
	anon.must(422, `"email"`, "POST", "/api/v1/auth/forgot-password", map[string]string{"email": "nope"})

	// Unknown address: the same answer, no mail.
	_, unknown := anon.do("POST", "/api/v1/auth/forgot-password", map[string]string{"email": "ghost@example.com"})
	_, known := anon.do("POST", "/api/v1/auth/forgot-password", body)
	if unknown != known {
		t.Fatalf("unknown %q vs known %q", unknown, known)
	}
	got := e.waitMail(1)
	time.Sleep(50 * time.Millisecond)
	if got = e.mail.all(); len(got) != 1 || got[0].To[0] != "admin@example.com" || got[0].Tag != "auth.password_reset" {
		t.Fatalf("mail %+v", got)
	}
	first := resetLinkRe.FindStringSubmatch(got[0].Text)
	if first == nil || !strings.HasPrefix(got[0].Text, "Hello Admin,") {
		t.Fatalf("text %q", got[0].Text)
	}
	// Requesting changed nothing: the admin is still signed in.
	admin.must(200, `"email":"admin@example.com"`, "GET", "/api/v1/account", nil)

	// A second request replaces the first link.
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/forgot-password", body)
	second := resetLinkRe.FindStringSubmatch(e.waitMail(2)[1].Text)
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/reset-password", map[string]string{"token": first[1], "password": "another long password"})
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": second[1], "password": "another long password"})
	admin.must(401, "", "GET", "/api/v1/account", nil)          // using the link signs out
	if n := e.waitMail(3)[2]; n.Tag != "auth.security_notice" { // the owner hears of the change
		t.Errorf("security notice: %+v", n)
	}
	if !e.audit.has("auth.password_reset.requested") {
		t.Error("request not audited")
	}

	// Per-address limit (3 per hour; two used above).
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/forgot-password", body)
	anon.must(429, "rate_limited", "POST", "/api/v1/auth/forgot-password", body)
	e.waitMail(4)

	// A provider-only account gets a hint, no link; a disabled account nothing.
	ctx := context.Background()
	var oauthID, disabledID string
	_ = e.pool.QueryRow(ctx, `INSERT INTO auth.users (email, name) VALUES ('oauth@example.com', 'O') RETURNING id::text`).Scan(&oauthID)
	_, _ = e.pool.Exec(ctx, `INSERT INTO auth.identities (user_id, provider, subject) VALUES ($1, 'github', '42')`, oauthID)
	_ = e.pool.QueryRow(ctx, `INSERT INTO auth.users (email, name, password_hash, disabled_at) VALUES ('off@example.com', 'D', $1, now()) RETURNING id::text`,
		hashPassword(pw)).Scan(&disabledID)
	e.client().must(200, `"ok"`, "POST", "/api/v1/auth/forgot-password", map[string]string{"email": "off@example.com"})
	e.client().must(200, `"ok"`, "POST", "/api/v1/auth/forgot-password", map[string]string{"email": "oauth@example.com"})
	hint := e.waitMail(5)[4]
	if hint.To[0] != "oauth@example.com" || resetLinkRe.MatchString(hint.Text) || !strings.Contains(hint.Text, "sign in with GitHub") {
		t.Fatalf("hint %+v", hint)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(e.mail.all()); n != 5 {
		t.Errorf("disabled account got mail: %d", n)
	}
}

func TestAdminMail(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	user := e.client()
	user.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})

	admin.must(200, `"enabled":false`, "GET", "/api/v1/auth/admin/mail", nil)
	admin.must(409, "mail_disabled", "POST", "/api/v1/auth/admin/mail/test", nil)
	smtp := map[string]any{"host": "smtp.example.com", "from": "pw@example.com"}
	user.must(404, "", "PUT", "/api/v1/auth/admin/mail", smtp)
	e.pool.Exec(context.Background(), `UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`)
	admin.must(403, "reauth_required", "PUT", "/api/v1/auth/admin/mail", smtp)
	admin.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	admin.must(200, `"enabled":true`, "PUT", "/api/v1/auth/admin/mail", smtp)
	if !e.audit.has("auth.mail.updated") {
		t.Error("settings change not audited")
	}
	user.must(404, "", "GET", "/api/v1/auth/admin/mail", nil)
	user.must(404, "", "POST", "/api/v1/auth/admin/mail/test", nil)
	admin.must(200, `"host":"smtp.example.com","port":587`, "GET", "/api/v1/auth/admin/mail", nil)
	admin.must(200, `"ok":true`, "POST", "/api/v1/auth/admin/mail/test", nil)
	if got := e.mail.all(); len(got) != 1 || got[0].To[0] != "admin@example.com" {
		t.Fatalf("sent %+v", got)
	}
	e.mail.sendErr = errors.New("SMTP authentication rejected (535)")
	admin.must(200, `"error":"SMTP authentication rejected (535)"`, "POST", "/api/v1/auth/admin/mail/test", nil)
	if !e.audit.has("auth.mail.tested") {
		t.Error("test not audited")
	}
}

func TestSecurityMail(t *testing.T) {
	e := newEnv(t, nil, nil)
	admin := e.setupAdmin()
	e.mail.enabled = true
	admin.must(200, `"ok"`, "POST", "/api/v1/account/password", map[string]string{"currentPassword": pw, "newPassword": "another long password"})
	got := e.waitMail(1)
	if got[0].Tag != "auth.security_notice" || got[0].To[0] != "admin@example.com" || !strings.Contains(got[0].Text, "password was changed") {
		t.Errorf("security mail: %+v", got[0])
	}
}
