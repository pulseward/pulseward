// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

var adminLogin = map[string]string{"email": "admin@example.com", "password": pw}

// addPasskey gives the only user a passkey row (no real credential) and returns new recovery codes,
// as adding a passkey as the first factor does.
func (e *env) addPasskey() (codes []string) {
	e.t.Helper()
	ctx := context.Background()
	uid := e.userID("admin@example.com")
	e.exec(`INSERT INTO auth.passkeys (user_id, credential_id, credential, name) VALUES ($1, '\x01', '{}', 'Laptop')`, uid)
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) (err error) {
		codes, err = e.mod.replaceRecoveryCodes(ctx, tx, uid)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return codes
}

func (e *env) count(sql string) (n int) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) enableTOTP(c *client) (secret string, codes []any) {
	e.t.Helper()
	secret = c.must(200, "otpauth://", "POST", "/api/v1/account/2fa/setup", nil)["secret"].(string)
	out := c.must(200, `"recoveryCodes":[`, "POST", "/api/v1/account/2fa/enable", map[string]string{"code": e.secretCode(secret, 0)})
	return secret, out["recoveryCodes"].([]any)
}

// A passkey is a second factor for password sign-ins; sessions and API tokens count as 2FA only
// while the account still has a factor.
func TestPasskeyIsSecondFactor(t *testing.T) {
	e := newEnv(t, nil, nil)
	reg := kernel.NewRegistry()
	_ = reg.Add("uptime", []kernel.Permission{{Key: "uptime.monitors.view", Label: "View", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer}})
	e.mod.SetCatalog(reg, nil)
	ctx := context.Background()
	admin := e.setupAdmin()
	admin.must(200, `"totpEnabled":false,"hasPasskey":false`, "GET", "/api/v1/account", nil)
	codes := e.addPasskey()
	admin.must(200, `"totpEnabled":false,"hasPasskey":true`, "GET", "/api/v1/account", nil)
	admin.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)
	admin.must(200, `"totpEnabled":false,"hasPasskey":true,"createdAt":"`, "GET", "/api/v1/auth/admin/users", nil)
	uid := e.userID("admin@example.com")
	if users, err := e.mod.Users(ctx, []string{uid}); err != nil || !users[uid].TwoFactor {
		t.Errorf("Users: %+v, %v", users, err)
	}

	c := e.client()
	c.must(200, "two_factor_required", "POST", "/api/v1/auth/login", adminLogin)
	if c.cookie(sessionCookie) != "" || c.cookie(twoFactorCookie) == "" {
		t.Fatal("expected only the pending 2FA cookie")
	}
	c.must(200, `"ok"`, "POST", "/api/v1/auth/login/2fa", map[string]string{"code": codes[0]})
	c.must(422, `"code":"is required"`, "POST", "/api/v1/account/reauth", map[string]string{"password": pw})
	token := c.must(201, "pwt_", "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"*"}})["secret"].(string)

	check := func(want bool) {
		t.Helper()
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.cookie(sessionCookie)})
		p, err := e.mod.Authenticate(r)
		if err != nil || p.TwoFactor != want {
			t.Errorf("session: TwoFactor %v, %v, want %v", p.TwoFactor, err, want)
		}
		if ps, err := e.mod.SessionPrincipals(ctx, []string{p.SessionID}); err != nil || ps[p.SessionID].TwoFactor != want {
			t.Errorf("SessionPrincipals: %+v, %v, want %v", ps, err, want)
		}
		r = httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		if p, err := e.mod.Authenticate(r); err != nil || p.TwoFactor != want {
			t.Errorf("token: TwoFactor %v, %v, want %v", p.TwoFactor, err, want)
		}
	}
	check(true)
	e.exec(`DELETE FROM auth.passkeys`)
	check(false)
}

func TestPasskeyIsSecondFactorForOAuth(t *testing.T) {
	idp := newFakeIdP(t, "")
	e := newEnv(t, nil, func(c *Config) {
		c.Providers = []ProviderConfig{{ID: "okta", Label: "Okta", Issuer: idp.issuer(), ClientID: idp.clientID, ClientSecret: "s"}}
	})
	e.setupAdmin()
	e.exec(`INSERT INTO auth.identities (user_id, provider, subject) SELECT id, 'okta', 'u-1' FROM auth.users`)
	e.addPasskey()
	c := e.client()
	if loc := idp.signIn(t, c, "okta", "redirect=/x", map[string]any{"sub": "u-1"}); loc != "/login/2fa?redirect=%2Fx" {
		t.Fatalf("redirect: %s", loc)
	}
	if c.cookie(sessionCookie) != "" || c.cookie(twoFactorCookie) == "" {
		t.Fatal("OAuth sign-in bypassed the passkey")
	}
}

// Wrong recovery codes are counted without an authenticator app too.
func TestCodeLockoutWithoutTOTP(t *testing.T) {
	e := newEnv(t, nil, nil)
	admin := e.setupAdmin()
	codes := e.addPasskey()
	c := e.client()
	c.must(200, "two_factor_required", "POST", "/api/v1/auth/login", adminLogin)
	for range maxCodeFailures {
		c.must(422, `"code":"is wrong"`, "POST", "/api/v1/auth/login/2fa", map[string]string{"code": "wrong-code"})
	}
	// Through reauth: its in-memory limit is still unused, so only the stored count can refuse.
	right := map[string]string{"code": codes[0]}
	admin.must(429, "Too many wrong codes", "POST", "/api/v1/account/reauth", right)
	// The counting row is no authenticator app.
	admin.must(200, `"totpEnabled":false`, "GET", "/api/v1/account", nil)
	admin.must(409, "two_factor_not_set_up", "POST", "/api/v1/account/2fa/enable", map[string]string{"code": "000000"})
	admin.must(409, "two_factor_disabled", "POST", "/api/v1/account/2fa/disable", right)

	e.exec(`UPDATE auth.totp SET failed_at = now() - interval '2 hours'`)
	admin.must(200, `"ok"`, "POST", "/api/v1/account/reauth", right)
	if n := e.count(`SELECT failures FROM auth.totp`); n != 0 {
		t.Errorf("%d failures after a right code", n)
	}
}

// Migration 0011 keeps TOTP rows as they are, so a lockout from before the upgrade still holds.
func TestPasskeyMigrationKeepsTOTP(t *testing.T) {
	e := newEnv(t, nil, nil)
	c := e.setupAdmin()
	secret, _ := e.enableTOTP(c)
	e.exec(`UPDATE auth.totp SET failures = 10, failed_at = now()`)
	// Back to the schema of 0010.
	e.exec(`DROP TABLE auth.passkeys, auth.passkey_challenges`)
	e.exec(`ALTER TABLE auth.totp ALTER COLUMN secret SET NOT NULL`)
	row := func() (s string) {
		t.Helper()
		if err := e.pool.QueryRow(context.Background(), `SELECT t::text || ' ' || t.xmin::text FROM auth.totp t`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := row()
	sql, err := os.ReadFile("migrations/0011_passkeys.sql")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(string(sql))
	if after := row(); after != before {
		t.Errorf("auth.totp row changed: %s, was %s", after, before)
	}
	c.must(429, "Too many wrong codes", "POST", "/api/v1/account/reauth", map[string]string{"code": e.secretCode(secret, 1)})
}

// With a passkey the authenticator app is not the first factor: enabling it creates no recovery
// codes and signs nobody out, and disabling it keeps the codes and 2FA.
func TestTOTPNextToPasskey(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.mail.enabled = true
	c := e.setupAdmin()
	other := e.client()
	other.must(200, `"ok"`, "POST", "/api/v1/auth/login", adminLogin)
	codes := e.addPasskey()

	if _, created := e.enableTOTP(c); len(created) != 0 {
		t.Errorf("recovery codes replaced: %v", created)
	}
	other.must(200, `"totpEnabled":true,"hasPasskey":true`, "GET", "/api/v1/account", nil)
	if n := e.count(`SELECT count(*) FROM auth.sessions WHERE two_factor OR revoked_at IS NOT NULL`); n != 0 {
		t.Errorf("%d sessions changed", n)
	}

	c.must(200, `"ok"`, "POST", "/api/v1/account/2fa/disable", map[string]string{"code": codes[0]})
	c.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)
	c.must(200, `"totpEnabled":false,"hasPasskey":true`, "GET", "/api/v1/account", nil)
	if n := e.count(`SELECT count(*) FROM auth.recovery_codes WHERE used_at IS NULL`); n != 9 {
		t.Errorf("%d recovery codes left, want 9", n)
	}
	if !e.audit.hasMeta("auth.two_factor.disabled", "two_factor_on", true) {
		t.Error("audit does not say that 2FA is still on")
	}
	sent := e.mail.all()
	if last := sent[len(sent)-1]; !strings.Contains(last.Text, "authenticator app was removed") || strings.Contains(last.Subject+last.Text, "turned off") {
		t.Errorf("notice: %+v", last)
	}

	// Without a passkey it is the first and the last factor.
	e.exec(`DELETE FROM auth.passkeys`)
	_, created := e.enableTOTP(c)
	if len(created) != recoveryCodeCount {
		t.Fatalf("%d recovery codes", len(created))
	}
	other.must(401, "", "GET", "/api/v1/account", nil)
	c.must(200, `"ok"`, "POST", "/api/v1/account/2fa/disable", map[string]string{"code": created[0].(string)})
	c.must(200, `"twoFactorEnabled":false`, "GET", "/api/v1/account", nil)
	if n := e.count(`SELECT count(*) FROM auth.recovery_codes`); n != 0 {
		t.Errorf("%d recovery codes left", n)
	}
	sent = e.mail.all()
	if last := sent[len(sent)-1]; last.Subject != "Two-factor authentication was turned off" {
		t.Errorf("notice: %+v", last)
	}
}

// First password on an account with a passkey: a code is proof but not demanded, unless TOTP is on.
func TestFirstPasswordWithPasskey(t *testing.T) {
	e := newEnv(t, nil, nil)
	c := e.setupAdmin()
	codes := e.addPasskey()
	noPassword := func() { e.exec(`UPDATE auth.users SET password_hash = NULL`) }
	set := func(status int, want, code string) {
		t.Helper()
		c.must(status, want, "POST", "/api/v1/account/password", map[string]string{"newPassword": pw, "code": code})
	}

	noPassword()
	set(200, `"ok"`, "") // recent sign-in
	noPassword()
	e.exec(`UPDATE auth.sessions SET created_at = now() - interval '1 hour'`)
	set(403, "reauth_required", "")
	set(422, `"code":"is wrong"`, "wrong-code")
	set(200, `"ok"`, codes[0])

	noPassword()
	e.exec(`UPDATE auth.sessions SET created_at = now()`)
	e.enableTOTP(c)
	set(422, `"code":"is required"`, "")
	set(200, `"ok"`, codes[1])
}

func TestPasskeyProviderReserved(t *testing.T) {
	t.Setenv("PULSEWARD_OIDC_PROVIDERS", "passkey")
	t.Setenv("PULSEWARD_OIDC_PASSKEY_ISSUER", "https://idp.example.com")
	t.Setenv("PULSEWARD_OIDC_PASSKEY_CLIENT_ID", "id")
	t.Setenv("PULSEWARD_OIDC_PASSKEY_CLIENT_SECRET", "secret")
	if _, err := providersFromEnv(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("provider ID passkey: %v", err)
	}
}
