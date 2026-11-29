// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Sessions that are not recent must confirm (reauth) before handing out an authenticator,
// recovery codes or a linked account; 2FA users confirm with a code, never the password alone.
func TestReauthAndSessionTwoFactor(t *testing.T) {
	e := newEnv(t, nil, nil)
	ctx := context.Background()
	c := e.setupAdmin()
	other := e.client()
	other.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	age := func() {
		e.pool.Exec(ctx, `UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`)
	}

	age()
	c.must(403, "reauth_required", "POST", "/api/v1/account/2fa/setup", nil)
	c.must(422, `"password":"is wrong"`, "POST", "/api/v1/account/reauth", map[string]string{"password": "not the password"})
	c.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	secret := c.must(200, "otpauth://", "POST", "/api/v1/account/2fa/setup", nil)["secret"].(string)
	codes := c.must(200, "recoveryCodes", "POST", "/api/v1/account/2fa/enable", map[string]string{"code": e.secretCode(secret, 0)})["recoveryCodes"].([]any)

	// Enabling 2FA signs out the other sessions; this one counts as having passed 2FA.
	other.must(401, "", "GET", "/api/v1/account", nil)
	var sessionTwoFactor bool
	e.pool.QueryRow(ctx, `SELECT two_factor FROM auth.sessions WHERE revoked_at IS NULL`).Scan(&sessionTwoFactor)
	if !sessionTwoFactor {
		t.Fatal("enabling session should count as 2FA")
	}

	// Recovery codes: a stale session needs a code, the password is not enough.
	age()
	c.must(403, "reauth_required", "POST", "/api/v1/account/2fa/recovery-codes", nil)
	c.must(422, `"code":"is required"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	c.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"code": codes[0].(string)})
	c.must(200, "recoveryCodes", "POST", "/api/v1/account/2fa/recovery-codes", nil)

	// Persistent lockout after too many wrong codes, even with a right one.
	e.pool.Exec(ctx, `UPDATE auth.totp SET failures = 10, failed_at = now()`)
	c.must(429, "rate_limited", "POST", "/api/v1/account/reauth", map[string]string{"code": e.secretCode(secret, 1)})
	e.pool.Exec(ctx, `UPDATE auth.totp SET failed_at = now() - interval '2 hours'`)
	c.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"code": e.secretCode(secret, 1)})
}

// A session from before the user enabled 2FA (elsewhere, or before this migration) never counts
// as having passed 2FA.
func TestSessionTwoFactorNotInherited(t *testing.T) {
	e := newEnv(t, nil, nil)
	c := e.setupAdmin()
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.cookie(sessionCookie)})
	e.pool.Exec(context.Background(), `INSERT INTO auth.totp (user_id, secret, enabled_at) SELECT id, '\x00', now() FROM auth.users`)
	p, err := e.mod.authenticateSession(req)
	if err != nil || p.TwoFactor {
		t.Fatalf("session from before 2FA: twoFactor=%v err=%v", p.TwoFactor, err)
	}
}

func TestResetRevokesLinksAndIdentities(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	ctx := context.Background()
	admin := e.setupAdmin()
	u := e.client()
	u.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})
	uid := u.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)
	e.pool.Exec(ctx, `INSERT INTO auth.identities (user_id, provider, subject) VALUES ($1, 'github', 'attacker')`, uid)
	link := func() string {
		url := admin.must(200, "", "POST", "/api/v1/auth/admin/users/"+uid+"/reset-link", nil)["url"].(string)
		return url[len(url)-43:]
	}
	first, second := link(), link()
	anon := e.client()
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": second, "password": "brand new password"})
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/reset-password", map[string]string{"token": first, "password": "another new password"})
	var n int
	e.pool.QueryRow(ctx, `SELECT count(*) FROM auth.identities`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d identities survived the reset", n)
	}
}

// Failed logins from one source do not lock the account for others.
func TestLoginLockoutPerSource(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.setupAdmin()
	for range 10 {
		e.mod.allowAccount("login:email-ip:admin@example.com|203.0.113.9", limitPerEmail)
	}
	e.client().must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	// Successful sign-ins do not count.
	for range 12 {
		e.client().must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	}
}

// A first password (without 2FA) and an API token outlive the session: a stale session must
// confirm first. A password-less account without 2FA confirms by signing in again (409).
func TestReauthFirstPasswordAndToken(t *testing.T) {
	e := newEnv(t, nil, nil)
	reg := kernel.NewRegistry()
	_ = reg.Add("uptime", []kernel.Permission{{Key: "uptime.monitors.view", Label: "View", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer}})
	e.mod.SetCatalog(reg, nil)
	ctx := context.Background()
	c := e.setupAdmin()
	age := func() {
		e.pool.Exec(ctx, `UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`)
	}
	tok := map[string]any{"name": "ci", "scopes": []string{"*"}}

	age()
	c.must(403, "reauth_required", "POST", "/api/v1/account/tokens", tok)
	c.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	c.must(201, `"secret":"pwt_`, "POST", "/api/v1/account/tokens", tok)

	e.pool.Exec(ctx, `UPDATE auth.users SET password_hash = NULL`) // as if signed up via OAuth
	first := map[string]string{"newPassword": "a brand new password"}
	age()
	c.must(403, "reauth_required", "POST", "/api/v1/account/password", first)
	c.must(409, "reauth_sign_in", "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	e.pool.Exec(ctx, `UPDATE auth.sessions SET created_at = now()`) // a fresh sign-in
	c.must(200, `"ok"`, "POST", "/api/v1/account/password", first)
}
