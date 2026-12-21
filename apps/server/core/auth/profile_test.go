// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
)

func (e *env) register(name string) *client {
	c := e.client()
	c.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": name, "email": name + "@example.com", "password": pw})
	return c
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func TestChangeEmail(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	u := e.register("ann")
	change := func(want int, contains, email string) {
		t.Helper()
		u.must(want, contains, "POST", "/api/v1/account/email", map[string]string{"email": email})
	}

	// Without SMTP the address changes at once and is unverified.
	change(422, "valid email", "nope")
	change(422, "already your address", "Ann@example.com")
	change(422, "already registered", "ADMIN@example.com")
	change(200, `"changed"`, "ann2@example.com")
	u.must(200, `"emailVerified":false`, "GET", "/api/v1/account", nil)
	u.must(200, "ann2@example.com", "GET", "/api/v1/account", nil)

	// With SMTP only the link does it, and the old address hears of both steps.
	e.mail.mu.Lock()
	e.mail.enabled = true
	e.mail.mu.Unlock()
	e.mod.byAccount = ratelimit.NewWindow()
	request := func(email string) string {
		t.Helper()
		before := len(e.mail.all())
		change(200, `"sent"`, email)
		sent := e.mail.all()[before:]
		if len(sent) != 2 || sent[0].To[0] != email || sent[1].To[0] != "ann2@example.com" || strings.Contains(sent[1].Text, "/verify-email/") {
			t.Fatalf("mails %+v", sent)
		}
		return verifyLinkRe.FindStringSubmatch(sent[0].Text)[1]
	}
	anon := e.client()
	open := func(want int, contains, token string) {
		t.Helper()
		anon.must(want, contains, "POST", "/api/v1/auth/verify-email", map[string]string{"token": token})
	}
	stopped := request("eve@example.com")
	u.must(200, "ann2@example.com", "GET", "/api/v1/account", nil)
	u.must(200, `"ok"`, "POST", "/api/v1/account/password", map[string]string{"currentPassword": pw, "newPassword": "another long password"})
	open(400, "invalid_token", stopped) // a new password stops a pending change

	e.exec(`INSERT INTO auth.password_resets (token_hash, user_id, expires_at) SELECT '\x01', id, now() + interval '1 hour' FROM auth.users WHERE email = 'ann2@example.com'`)
	first, second := request("ann3@example.com"), request("ann4@example.com")
	open(200, `"changed"`, first)
	open(400, "invalid_token", first)
	open(400, "invalid_token", second) // made for the previous address
	u.must(200, "ann3@example.com", "GET", "/api/v1/account", nil)
	u.must(200, `"emailVerified":true`, "GET", "/api/v1/account", nil)
	var live int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM auth.password_resets WHERE used_at IS NULL`).Scan(&live)
	if live != 0 {
		t.Error("a reset link mailed to the old address still works")
	}
	if last := e.mail.all(); last[len(last)-1].To[0] != "ann2@example.com" {
		t.Errorf("the old address was not told: %+v", last[len(last)-1])
	}

	// Back to the old address: the used link and the one never opened stay dead.
	change(200, `"sent"`, "ann2@example.com")
	mails := e.mail.all()
	open(200, `"changed"`, verifyLinkRe.FindStringSubmatch(mails[len(mails)-2].Text)[1])
	open(400, "invalid_token", first)
	open(400, "invalid_token", second)
	e.exec(`UPDATE auth.users SET email = 'ann3@example.com' WHERE email = 'ann2@example.com'`)

	// The address was taken after the request; an expired link; a stale session.
	if err := e.mod.setEmail(t.Context(), emailChange{User: e.userID("ann3@example.com"), Old: "ann3@example.com", New: "admin@example.com",
		Password: e.mark("ann3@example.com"), Verified: e.verified("ann3@example.com")}, true); err != errEmailTaken {
		t.Errorf("taken address: %v", err)
	}
	if c, ok := e.mod.openEmailChange(second); !ok || time.Until(c.Expires) > verifyTTL {
		t.Errorf("link %+v %v", c, ok)
	}
	e.exec(`UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`)
	change(403, "reauth_required", "ann5@example.com")
	admin.must(200, "admin@example.com", "GET", "/api/v1/account", nil)
	for _, a := range []string{"auth.email.change_requested", "auth.email.changed"} {
		if !e.audit.has(a) {
			t.Errorf("%s not audited", a)
		}
	}
}

func (e *env) userID(email string) (id string) {
	_ = e.pool.QueryRow(e.t.Context(), `SELECT id::text FROM auth.users WHERE email = $1`, email).Scan(&id)
	return id
}

func (e *env) verified(email string) (at *time.Time) {
	_ = e.pool.QueryRow(e.t.Context(), `SELECT email_verified_at FROM auth.users WHERE email = $1`, email).Scan(&at)
	return at
}

func (e *env) mark(email string) []byte {
	var hash *string
	_ = e.pool.QueryRow(e.t.Context(), `SELECT password_hash FROM auth.users WHERE email = $1`, email).Scan(&hash)
	return passwordMark(hash)
}

func TestDeleteAccount(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin, ann, owner := e.setupAdmin(), e.register("ann"), e.register("owner")
	del := func(c *client, want int, contains, confirm string) {
		t.Helper()
		c.must(want, contains, "DELETE", "/api/v1/account", map[string]string{"confirm": confirm})
	}
	del(ann, 422, "confirm", "")
	del(ann, 422, "confirm", "admin@example.com")
	del(admin, 409, "last_admin", "admin@example.com")
	del(owner, 409, "last_owner", "owner@example.com")
	e.exec(`UPDATE auth.sessions SET created_at = now() - interval '1 hour' WHERE user_id = $1`, e.userID("ann@example.com"))
	del(ann, 403, "reauth_required", "ann@example.com")
	ann.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	del(ann, 204, "", "Ann@example.com")
	if ann.cookie(sessionCookie) != "" || e.userID("ann@example.com") != "" || !e.audit.has("auth.user.deleted") {
		t.Error("the account is still there")
	}
	ann.must(200, `"user":null`, "GET", "/api/v1/auth/session", nil)
	e.client().must(401, "invalid_credentials", "POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": pw})
	owner.must(200, "owner@example.com", "GET", "/api/v1/account", nil)

	// A second admin may go.
	e.exec(`UPDATE auth.users SET instance_admin = true WHERE email = 'owner@example.com'`)
	del(admin, 204, "", "admin@example.com")
}

func TestSignOutOtherSessions(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	e.setupAdmin()
	here, other := e.register("ann"), e.register("bob")
	there := e.client()
	there.must(200, "", "POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": pw})
	here.must(204, "", "DELETE", "/api/v1/account/sessions", nil)
	here.must(200, "ann@example.com", "GET", "/api/v1/account", nil)
	there.must(401, "", "GET", "/api/v1/account", nil)
	other.must(200, "bob@example.com", "GET", "/api/v1/account", nil) // someone else's stay
	if !e.audit.has("auth.session.others_revoked") {
		t.Error("not audited")
	}
}
