// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestSetupAndLogin(t *testing.T) {
	e := newEnv(t, nil, nil)
	c := e.client()
	c.must(200, `"needsSetup":true`, "GET", "/api/v1/auth/session", nil)
	c.must(200, `"user":null`, "GET", "/api/v1/auth/session", nil)

	noCSRF := e.client()
	noCSRF.xrw = false
	noCSRF.must(403, "csrf", "POST", "/api/v1/auth/setup", map[string]string{"name": "A", "email": "a@example.com", "password": pw})

	c.must(422, `"password":"must be at least 12 characters"`, "POST", "/api/v1/auth/setup",
		map[string]string{"name": "A", "email": "a@example.com", "password": "short"})
	c.must(422, `"email"`, "POST", "/api/v1/auth/setup", map[string]string{"name": "A", "email": "nope", "password": pw})

	c.must(200, `"ok"`, "POST", "/api/v1/auth/setup", map[string]string{"name": "Admin", "email": "Admin@Example.com", "password": pw})
	s := c.must(200, `"instanceAdmin":true`, "GET", "/api/v1/auth/session", nil)
	if s["needsSetup"] != false || !strings.Contains(fmt.Sprint(s["user"]), "avatarUrl:<nil>") {
		t.Fatalf("session: %v", s)
	}
	e.client().must(409, "already_set_up", "POST", "/api/v1/auth/setup", map[string]string{"name": "B", "email": "b@example.com", "password": pw})

	c.must(204, "", "POST", "/api/v1/auth/logout", nil)
	c.must(200, `"user":null`, "GET", "/api/v1/auth/session", nil)
	c.must(401, "unauthenticated", "GET", "/api/v1/account", nil)
	c.must(401, "unauthenticated", "GET", "/api/v1/geoip", nil)

	// Unknown email and wrong password look the same.
	_, wrong := c.do("POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": "wrong password!!"})
	_, unknown := c.do("POST", "/api/v1/auth/login", map[string]string{"email": "ghost@example.com", "password": "wrong password!!"})
	if wrong != unknown || !strings.Contains(wrong, "invalid_credentials") {
		t.Fatalf("wrong password %q vs unknown email %q", wrong, unknown)
	}
	c.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "ADMIN@example.com", "password": pw})
	c.must(200, `"email":"Admin@Example.com"`, "GET", "/api/v1/account", nil)
	c.must(200, `"sources":[]`, "GET", "/api/v1/geoip", nil) // TestMain unsets PULSEWARD_GEOIP_DB
	c.must(200, `"location":{"ip":"203.0.113.9"}`, "GET", "/api/v1/geoip?ip=203.0.113.9", nil)
	c.must(422, `"ip"`, "GET", "/api/v1/geoip?ip=nope", nil)
	c.must(200, `"method":"password","device":"`, "GET", "/api/v1/account/sessions", nil)
	c.must(200, `"name":"Renamed"`, "PATCH", "/api/v1/account", map[string]string{"name": "Renamed"})
	c.must(422, `"name"`, "PATCH", "/api/v1/account", map[string]string{"name": " "})

	for _, a := range []string{"auth.user.created", "auth.user.signed_in", "auth.user.sign_in_failed", "auth.user.updated"} {
		if !e.audit.has(a) {
			t.Errorf("audit %s missing", a)
		}
	}
	for i, actor := range e.audit.actors {
		// A failed sign-in has no actor: whoever tried is unknown.
		if actor == "" && e.audit.events[i].Action != "auth.user.sign_in_failed" {
			t.Errorf("audit event %s without actor", e.audit.events[i].Action)
		}
	}
}

func TestSetupIsRaceSafe(t *testing.T) {
	e := newEnv(t, nil, nil)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Go(func() {
			codes[i], _ = e.client().do("POST", "/api/v1/auth/setup",
				map[string]string{"name": "A", "email": fmt.Sprintf("a%d@example.com", i), "password": pw})
		})
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		}
	}
	var n int
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM auth.users`).Scan(&n)
	if ok != 1 || n != 1 {
		t.Fatalf("%d setups succeeded, %d users (codes %v)", ok, n, codes)
	}
}

func TestSessionLifetime(t *testing.T) {
	e := newEnv(t, nil, nil)
	c := e.setupAdmin()
	ctx := context.Background()
	c.must(200, "", "GET", "/api/v1/account", nil)

	// last_seen is refreshed at most once a minute.
	e.pool.Exec(ctx, `UPDATE auth.sessions SET last_seen_at = now() - interval '30 seconds'`)
	c.must(200, "", "GET", "/api/v1/account", nil)
	var age time.Duration
	e.pool.QueryRow(ctx, `SELECT extract(epoch FROM now() - last_seen_at)::bigint * 1000000000 FROM auth.sessions`).Scan(&age)
	if age < 25*time.Second {
		t.Fatalf("last_seen refreshed within a minute (age %s)", age)
	}
	e.pool.Exec(ctx, `UPDATE auth.sessions SET last_seen_at = now() - interval '2 minutes'`)
	c.must(200, "", "GET", "/api/v1/account", nil)
	e.pool.QueryRow(ctx, `SELECT extract(epoch FROM now() - last_seen_at)::bigint * 1000000000 FROM auth.sessions`).Scan(&age)
	if age > 5*time.Second {
		t.Fatalf("last_seen not refreshed (age %s)", age)
	}

	e.pool.Exec(ctx, `UPDATE auth.sessions SET last_seen_at = now() - interval '8 days'`)
	c.must(401, "", "GET", "/api/v1/account", nil)
	e.pool.Exec(ctx, `UPDATE auth.sessions SET last_seen_at = now(), expires_at = now() - interval '1 second'`)
	c.must(401, "", "GET", "/api/v1/account", nil)
}

func TestRegisterPolicy(t *testing.T) {
	e := newEnv(t, map[string]string{"inv1": "Invited@Example.com"}, nil)
	body := func(email, invite string) map[string]string {
		return map[string]string{"name": "N", "email": email, "password": pw, "invite": invite}
	}
	e.client().must(409, "needs_setup", "POST", "/api/v1/auth/register", body("x@example.com", ""))
	e.setupAdmin()
	e.client().must(403, "signup_closed", "POST", "/api/v1/auth/register", body("x@example.com", ""))
	e.client().must(403, "invalid_invitation", "POST", "/api/v1/auth/register", body("x@example.com", "nope"))
	e.client().must(422, "invited address", "POST", "/api/v1/auth/register", body("other@example.com", "inv1"))
	c := e.client()
	c.must(200, `"ok"`, "POST", "/api/v1/auth/register", body("invited@example.com", "inv1"))
	c.must(200, `"instanceAdmin":false`, "GET", "/api/v1/account", nil)

	open := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	open.setupAdmin()
	open.client().must(200, `"ok"`, "POST", "/api/v1/auth/register", body("x@example.com", ""))
	open.client().must(422, "already registered", "POST", "/api/v1/auth/register", body("X@example.com", ""))
}

func (e *env) secretCode(secret string, offset int64) string {
	raw, err := b32.DecodeString(secret)
	if err != nil {
		e.t.Fatal(err)
	}
	return hotp(raw, uint64(totpStep(time.Now())+offset), 6)
}

func TestTwoFactor(t *testing.T) {
	e := newEnv(t, nil, nil)
	c := e.setupAdmin()
	setup := c.must(200, "otpauth://totp/", "POST", "/api/v1/account/2fa/setup", nil)
	secret := setup["secret"].(string)
	c.must(422, `"code":"is wrong"`, "POST", "/api/v1/account/2fa/enable", map[string]string{"code": "000000"})
	enableCode := e.secretCode(secret, 0)
	en := c.must(200, "recoveryCodes", "POST", "/api/v1/account/2fa/enable", map[string]string{"code": enableCode})
	codes := en["recoveryCodes"].([]any)
	if len(codes) != 10 {
		t.Fatalf("%d recovery codes", len(codes))
	}
	c.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)
	c.must(409, "two_factor_enabled", "POST", "/api/v1/account/2fa/setup", nil)

	var uid string
	e.pool.QueryRow(context.Background(), `SELECT id::text FROM auth.users`).Scan(&uid)
	if users, _ := e.mod.Users(context.Background(), []string{uid}); !users[uid].TwoFactor {
		t.Fatal("Directory.Users does not report 2FA")
	}

	// Password sign-in now needs the second factor.
	l := e.client()
	l.must(200, "two_factor_required", "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	if l.cookie(sessionCookie) != "" || l.cookie(twoFactorCookie) == "" {
		t.Fatal("expected only the pending 2FA cookie")
	}
	l.must(401, "", "GET", "/api/v1/account", nil)
	e.client().must(401, "two_factor_expired", "POST", "/api/v1/auth/login/2fa", map[string]string{"code": "123456"})
	l.must(422, "is wrong", "POST", "/api/v1/auth/login/2fa", map[string]string{"code": enableCode}) // replay of the enable step
	next := e.secretCode(secret, 1)
	l.must(200, `"ok"`, "POST", "/api/v1/auth/login/2fa", map[string]string{"code": next})
	l.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)

	// Same step again in a new sign-in: replay rejected. Recovery codes work once.
	l2 := e.client()
	l2.must(200, "two_factor_required", "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	l2.must(422, "is wrong", "POST", "/api/v1/auth/login/2fa", map[string]string{"code": next})
	rc := strings.ToUpper(codes[0].(string))
	l2.must(200, `"ok"`, "POST", "/api/v1/auth/login/2fa", map[string]string{"code": rc})
	l3 := e.client()
	l3.must(200, "two_factor_required", "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	l3.must(422, "is wrong", "POST", "/api/v1/auth/login/2fa", map[string]string{"code": rc})

	regen := c.must(200, "recoveryCodes", "POST", "/api/v1/account/2fa/recovery-codes", nil)
	l3.must(422, "is wrong", "POST", "/api/v1/auth/login/2fa", map[string]string{"code": codes[1].(string)}) // old set invalidated
	l3.must(200, `"ok"`, "POST", "/api/v1/auth/login/2fa", map[string]string{"code": regen["recoveryCodes"].([]any)[0].(string)})

	// A hijacked session must not be able to set a first password and use it to drop 2FA:
	// a first password on a 2FA account needs a code, and disabling 2FA always needs a code.
	rcs := regen["recoveryCodes"].([]any)
	e.pool.Exec(context.Background(), `UPDATE auth.users SET password_hash = NULL`) // as if signed up via OAuth
	c.must(422, `"code":"is required"`, "POST", "/api/v1/account/password", map[string]string{"newPassword": "a brand new password"})
	c.must(422, `"code":"is wrong"`, "POST", "/api/v1/account/password", map[string]string{"newPassword": "a brand new password", "code": "000000"})
	c.must(200, `"ok"`, "POST", "/api/v1/account/password", map[string]string{"newPassword": pw, "code": rcs[1].(string)})
	c.must(400, "bad_json", "POST", "/api/v1/account/2fa/disable", map[string]string{"password": pw}) // password is no longer accepted
	c.must(422, `"code":"is required"`, "POST", "/api/v1/account/2fa/disable", map[string]string{})
	c.must(422, `"code":"is wrong"`, "POST", "/api/v1/account/2fa/disable", map[string]string{"code": "000000"})
	c.must(200, `"ok"`, "POST", "/api/v1/account/2fa/disable", map[string]string{"code": rcs[2].(string)})
	c.must(200, `"twoFactorEnabled":false`, "GET", "/api/v1/account", nil)
	e.client().must(200, `"status":"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})

	for _, a := range []string{"auth.two_factor.enabled", "auth.two_factor.disabled", "auth.recovery_codes.regenerated"} {
		if !e.audit.has(a) {
			t.Errorf("audit %s missing", a)
		}
	}
}

func TestPasswordChangeAndSessions(t *testing.T) {
	e := newEnv(t, nil, nil)
	a := e.setupAdmin()
	b := e.client()
	b.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})

	list := a.must(200, `"current":true`, "GET", "/api/v1/account/sessions", nil)["sessions"].([]any)
	if len(list) != 2 {
		t.Fatalf("%d sessions", len(list))
	}
	a.must(422, `"currentPassword":"is required"`, "POST", "/api/v1/account/password", map[string]string{"newPassword": "another long password"})
	a.must(422, `"currentPassword":"is wrong"`, "POST", "/api/v1/account/password",
		map[string]string{"currentPassword": "nope nope nope", "newPassword": "another long password"})
	a.must(200, `"ok"`, "POST", "/api/v1/account/password", map[string]string{"currentPassword": pw, "newPassword": "another long password"})
	a.must(200, "", "GET", "/api/v1/account", nil)
	b.must(401, "", "GET", "/api/v1/account", nil) // other sessions revoked

	b.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": "another long password"})
	var other string
	for _, s := range a.must(200, "", "GET", "/api/v1/account/sessions", nil)["sessions"].([]any) {
		if sm := s.(map[string]any); sm["current"] == false {
			other = sm["id"].(string)
		}
	}
	a.must(404, "not_found", "DELETE", "/api/v1/account/sessions/not-a-uuid", nil)
	a.must(204, "", "DELETE", "/api/v1/account/sessions/"+other, nil)
	b.must(401, "", "GET", "/api/v1/account", nil)
	if !e.audit.has("auth.password.changed") || !e.audit.has("auth.session.revoked") {
		t.Error("audit events missing")
	}
}

func TestIdentitiesLastMethod(t *testing.T) {
	e := newEnv(t, nil, nil)
	a := e.setupAdmin()
	ctx := context.Background()
	var uid, idA, idB string
	e.pool.QueryRow(ctx, `SELECT id::text FROM auth.users`).Scan(&uid)
	e.pool.QueryRow(ctx, `INSERT INTO auth.identities (user_id, provider, subject, email) VALUES ($1, 'github', '1', 'a@x') RETURNING id::text`, uid).Scan(&idA)
	e.pool.QueryRow(ctx, `INSERT INTO auth.identities (user_id, provider, subject, email) VALUES ($1, 'google', '2', 'a@x') RETURNING id::text`, uid).Scan(&idB)
	e.pool.Exec(ctx, `UPDATE auth.users SET password_hash = NULL`)

	a.must(200, `"provider":"github"`, "GET", "/api/v1/account/identities", nil)
	a.must(204, "", "DELETE", "/api/v1/account/identities/"+idA, nil)
	a.must(409, "last_sign_in_method", "DELETE", "/api/v1/account/identities/"+idB, nil)
	a.must(404, "", "DELETE", "/api/v1/account/identities/"+idA, nil)

	// A password-less user sets a first password without a current one.
	a.must(200, `"ok"`, "POST", "/api/v1/account/password", map[string]string{"newPassword": pw})
	a.must(204, "", "DELETE", "/api/v1/account/identities/"+idB, nil)
	if !e.audit.has("auth.identity.unlinked") {
		t.Error("audit missing")
	}
}

func TestAdminResetLink(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	u := e.client()
	u.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})
	uid := u.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)
	var adminID string
	e.pool.QueryRow(context.Background(), `SELECT id::text FROM auth.users WHERE instance_admin`).Scan(&adminID)

	u.must(404, "not_found", "POST", "/api/v1/auth/admin/users/"+adminID+"/reset-link", nil)
	admin.must(404, "not_found", "POST", "/api/v1/auth/admin/users/nope/reset-link", nil)
	e.pool.Exec(context.Background(), `UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`)
	admin.must(403, "reauth_required", "POST", "/api/v1/auth/admin/users/"+uid+"/reset-link", nil)
	admin.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	link := admin.must(200, e.srv.URL+"/reset-password/", "POST", "/api/v1/auth/admin/users/"+uid+"/reset-link", nil)["url"].(string)
	token := link[strings.LastIndex(link, "/")+1:]

	anon := e.client()
	anon.must(422, `"password"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": token, "password": "short"})
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": token, "password": "brand new password"})
	anon.must(400, "invalid_token", "POST", "/api/v1/auth/reset-password", map[string]string{"token": token, "password": "brand new password"})
	u.must(401, "", "GET", "/api/v1/account", nil) // sessions revoked
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "u@example.com", "password": "brand new password"})
	if !e.audit.has("auth.password_reset.created") {
		t.Error("audit missing")
	}
}

func TestAdminDisableUser(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	u := e.client()
	u.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})
	uid := u.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)
	adminID := admin.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)

	// Instance admins only.
	u.must(404, "not_found", "GET", "/api/v1/auth/admin/users", nil)
	u.must(404, "not_found", "POST", "/api/v1/auth/admin/users/"+adminID+"/disable", nil)
	admin.must(200, `"email":"u@example.com"`, "GET", "/api/v1/auth/admin/users", nil)
	admin.must(422, "self", "POST", "/api/v1/auth/admin/users/"+adminID+"/disable", nil)
	admin.must(404, "not_found", "POST", "/api/v1/auth/admin/users/nope/disable", nil)

	// Disabling revokes sessions and blocks sign-in (after the password check, so it reveals nothing).
	admin.must(204, "", "POST", "/api/v1/auth/admin/users/"+uid+"/disable", nil)
	u.must(401, "", "GET", "/api/v1/account", nil)
	c := e.client()
	c.must(401, "invalid_credentials", "POST", "/api/v1/auth/login", map[string]string{"email": "u@example.com", "password": "wrong password!!"})
	c.must(403, "account_disabled", "POST", "/api/v1/auth/login", map[string]string{"email": "u@example.com", "password": pw})
	admin.must(200, `"disabledAt":"`, "GET", "/api/v1/auth/admin/users", nil)

	admin.must(204, "", "POST", "/api/v1/auth/admin/users/"+uid+"/enable", nil)
	c.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "u@example.com", "password": pw})
	for _, a := range []string{"auth.user.disabled", "auth.user.enabled"} {
		if !e.audit.has(a) {
			t.Errorf("audit %s missing", a)
		}
	}
}

// Disabling never leaves the instance without an enabled admin, also when the caller's admin flag was
// revoked while its request ran (the handler sees a principal from before the change).
func TestAdminDisableLastAdmin(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	u := e.client()
	u.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})
	uid := u.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)
	adminID := admin.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)
	ctx := context.Background()
	if err := e.mod.CLIPromote(ctx, "u@example.com"); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "", "POST", "/api/v1/auth/admin/users/"+uid+"/disable", nil) // another admin remains
	admin.must(204, "", "POST", "/api/v1/auth/admin/users/"+uid+"/enable", nil)

	e.pool.Exec(ctx, `UPDATE auth.users SET instance_admin = false WHERE id = $1`, adminID)
	req := httptest.NewRequest("POST", "/api/v1/auth/admin/users/"+uid+"/disable", nil)
	req.SetPathValue("id", uid)
	req = req.WithContext(kernel.WithPrincipal(ctx, kernel.Principal{UserID: adminID, InstanceAdmin: true}))
	err := e.mod.setDisabled(httptest.NewRecorder(), req, true)
	if !errors.Is(err, errLastAdmin) {
		t.Fatalf("disabling the last enabled admin: %v", err)
	}
	var disabled bool
	e.pool.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM auth.users WHERE id = $1`, uid).Scan(&disabled)
	if disabled {
		t.Error("last admin disabled")
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.setupAdmin()
	c := e.client()
	// Per email: 10 per 15 minutes.
	for i := range 10 {
		if s, _ := c.do("POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": "wrong password!!"}); s != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, s)
		}
	}
	c.must(429, "rate_limited", "POST", "/api/v1/auth/login", map[string]string{"email": "admin@example.com", "password": pw})
	// Per IP: 20 per minute across emails.
	for i := range 9 {
		c.do("POST", "/api/v1/auth/login", map[string]string{"email": fmt.Sprintf("x%d@example.com", i), "password": "wrong password!!"})
	}
	c.must(429, "rate_limited", "POST", "/api/v1/auth/login", map[string]string{"email": "fresh@example.com", "password": "x"})
}

func TestAdminGrantAndCLI(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	admin := e.setupAdmin()
	u := e.client()
	u.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})
	uid := u.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)
	adminID := admin.must(200, "", "GET", "/api/v1/account", nil)["id"].(string)

	u.must(404, "not_found", "POST", "/api/v1/auth/admin/users/"+uid+"/admin", map[string]any{"admin": true})
	admin.must(422, `"admin"`, "POST", "/api/v1/auth/admin/users/"+uid+"/admin", map[string]any{})
	admin.must(409, "last_admin", "POST", "/api/v1/auth/admin/users/"+adminID+"/admin", map[string]any{"admin": false})
	// A recent sign-in is needed.
	e.pool.Exec(context.Background(), `UPDATE auth.sessions SET created_at = now() - interval '1 hour', reauth_at = NULL`)
	if s, _ := admin.do("POST", "/api/v1/auth/admin/users/"+uid+"/admin", map[string]any{"admin": true}); s != http.StatusForbidden {
		t.Fatalf("grant without recent auth: %d", s)
	}
	admin.must(200, `"ok"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	admin.must(204, "", "POST", "/api/v1/auth/admin/users/"+uid+"/admin", map[string]any{"admin": true})
	u.must(200, `"email":"u@example.com"`, "GET", "/api/v1/auth/admin/users", nil) // at once
	admin.must(204, "", "POST", "/api/v1/auth/admin/users/"+adminID+"/admin", map[string]any{"admin": false})
	admin.must(404, "not_found", "GET", "/api/v1/auth/admin/users", nil)
	for _, a := range []string{"auth.user.admin_granted", "auth.user.admin_revoked"} {
		if !e.audit.has(a) {
			t.Errorf("audit %s missing", a)
		}
	}

	// CLI: promote by email, and a reset link that also turns 2FA off.
	ctx := context.Background()
	if err := e.mod.CLIPromote(ctx, "ADMIN@example.com"); err != nil {
		t.Fatal(err)
	}
	admin.must(200, "", "GET", "/api/v1/auth/admin/users", nil)
	if err := e.mod.CLIPromote(ctx, "nobody@example.com"); err == nil {
		t.Error("promote of an unknown email")
	}
	e.pool.Exec(ctx, `INSERT INTO auth.totp (user_id, secret, enabled_at) VALUES ($1, '\x00', now())`, uid)
	// By default 2FA stays on; sessions are still revoked.
	if _, off, err := e.mod.CLIResetLink(ctx, "u@example.com", false); err != nil || off {
		t.Fatalf("reset keeping 2FA: %v %v", off, err)
	}
	u.must(401, "", "GET", "/api/v1/account", nil)
	var totp int
	e.pool.QueryRow(ctx, `SELECT count(*) FROM auth.totp WHERE user_id = $1`, uid).Scan(&totp)
	if totp != 1 || !e.audit.hasMeta("auth.password_reset.created", "twoFactorDisabled", false) {
		t.Errorf("2FA after a plain reset: %d rows", totp)
	}
	link, off, err := e.mod.CLIResetLink(ctx, "u@example.com", true)
	if err != nil || !off || !strings.HasPrefix(link, e.srv.URL+"/reset-password/") {
		t.Fatalf("reset link: %q %v %v", link, off, err)
	}
	if !e.audit.hasMeta("auth.password_reset.created", "twoFactorDisabled", true) {
		t.Error("audit twoFactorDisabled missing")
	}
	u.must(401, "", "GET", "/api/v1/account", nil) // the reset signs the account out at once
	anon := e.client()
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": link[strings.LastIndex(link, "/")+1:], "password": "brand new password"})
	anon.must(200, `"ok"`, "POST", "/api/v1/auth/login", map[string]string{"email": "u@example.com", "password": "brand new password"})
	if v := anon.must(200, "", "GET", "/api/v1/account", nil)["emailVerified"]; v == true {
		// registered without SMTP: unverified until a mailed link; the CLI link verifies nothing
		t.Errorf("CLI link verified the email")
	}
}

// Failed password sign-ins are counted in Postgres, so another instance sees them.
func TestLoginFailuresShared(t *testing.T) {
	e := newEnv(t, nil, nil)
	ctx := context.Background()
	other := New(e.mod.deps, e.mod.tenancy, e.mod.cfg)
	for range limitPerEmail.n {
		if err := e.mod.loginFailed(ctx, "login:email-ip:a@x|1.2.3.4", "login:email:a@x"); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := other.loginBlocked(ctx, "login:email-ip:a@x|1.2.3.4", "login:email:a@x"); err != nil || !b {
		t.Errorf("pair not blocked on the other instance: %v %v", b, err)
	}
	if b, _ := other.loginBlocked(ctx, "login:email-ip:a@x|5.6.7.8", "login:email:a@x"); b {
		t.Error("another source is blocked before the account cap")
	}
	// An expired window starts over.
	e.pool.Exec(ctx, `UPDATE auth.login_failures SET window_start = now() - interval '20 minutes'`)
	if b, _ := other.loginBlocked(ctx, "login:email-ip:a@x|1.2.3.4", "login:email:a@x"); b {
		t.Error("blocked after the window")
	}
	_ = e.mod.loginFailed(ctx, "login:email-ip:a@x|1.2.3.4", "login:email:a@x")
	var n int
	e.pool.QueryRow(ctx, `SELECT max(failures) FROM auth.login_failures`).Scan(&n)
	if n != 1 {
		t.Errorf("failures after the window: %d", n)
	}
}
