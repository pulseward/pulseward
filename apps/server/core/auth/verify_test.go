// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"regexp"
	"testing"
)

var verifyLinkRe = regexp.MustCompile(`/verify-email/([A-Za-z0-9_-]+)`)

func TestEmailVerification(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	ctx := context.Background()
	admin := e.setupAdmin()
	admin.must(200, `"emailVerified":true`, "GET", "/api/v1/account", nil) // the first user
	admin.must(200, `"openSignup":true`, "GET", "/api/v1/auth/admin/mail", nil)

	// Without SMTP: no mail, unverified, nothing to resend.
	u1 := e.client()
	u1.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U1", "email": "u1@example.com", "password": pw})
	u1.must(200, `"emailVerified":false`, "GET", "/api/v1/auth/session", nil)
	u1.must(409, "mail_disabled", "POST", "/api/v1/account/verify-email", nil)
	if len(e.mail.all()) != 0 {
		t.Fatal("mail sent without SMTP")
	}

	// With SMTP: sign-up mails a link; it verifies once.
	e.mail.mu.Lock()
	e.mail.enabled = true
	e.mail.mu.Unlock()
	e.client().must(200, `"emailVerification":true`, "GET", "/api/v1/auth/providers", nil)
	u2 := e.client()
	u2.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U2", "email": "u2@example.com", "password": pw})
	sent := e.mail.all()
	if len(sent) != 1 || sent[0].To[0] != "u2@example.com" || sent[0].Tag != "auth.email_verification" {
		t.Fatalf("mail %+v", sent)
	}
	link := verifyLinkRe.FindStringSubmatch(sent[0].Text)
	if link == nil {
		t.Fatalf("no link in %q", sent[0].Text)
	}
	u2.must(200, `"emailVerified":false`, "GET", "/api/v1/account", nil)
	anon := e.client()
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/verify-email", map[string]string{"token": "wrong"})
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/verify-email", map[string]string{"token": link[1]}) // any browser
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/verify-email", map[string]string{"token": link[1]})
	u2.must(200, `"emailVerified":true`, "GET", "/api/v1/account", nil)
	u2.must(409, "already_verified", "POST", "/api/v1/account/verify-email", nil)
	if !e.audit.has("auth.email.verified") {
		t.Error("verification not audited")
	}

	// Resend: limited to 3 per hour; a new link replaces the previous one.
	for range 3 {
		u1.must(200, `"ok"`, "POST", "/api/v1/account/verify-email", nil)
	}
	u1.must(429, "rate_limited", "POST", "/api/v1/account/verify-email", nil)
	sent = e.mail.all()
	first, last := verifyLinkRe.FindStringSubmatch(sent[1].Text), verifyLinkRe.FindStringSubmatch(sent[3].Text)
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/verify-email", map[string]string{"token": first[1]})

	// Expired links fail.
	if _, err := e.pool.Exec(ctx, `UPDATE auth.email_verifications SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/verify-email", map[string]string{"token": last[1]})

	var id string
	_ = e.pool.QueryRow(ctx, `SELECT id::text FROM auth.users WHERE email = 'u1@example.com'`).Scan(&id)
	if v, err := e.mod.EmailVerified(ctx, id); err != nil || v {
		t.Errorf("u1 verified %v %v", v, err)
	}
	// A self-service reset link was mailed to the address: using it verifies.
	e.client().must(200, `"ok"`, "POST", "/api/v1/auth/forgot-password", map[string]string{"email": "u1@example.com"})
	reset := resetLinkRe.FindStringSubmatch(e.waitMail(5)[4].Text)
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": reset[1], "password": "another long password"})
	if v, _ := e.mod.EmailVerified(ctx, id); !v {
		t.Error("self-service reset did not verify")
	}
}
