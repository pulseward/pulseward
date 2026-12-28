// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

const forgotPath = "/api/v1/auth/forgot-password"

// link gives the only user a linked account and returns its ID.
func (e *env) link(provider string) (id string) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.identities (user_id, provider, subject)
		SELECT id, $1, '1' FROM auth.users RETURNING id::text`, provider).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// A passkey is a way in, so the last linked account can go, but only while passkeys work here.
func TestUnlinkLastIdentityWithPasskey(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.client()
	c.signUp(setupPath, e.newKey(), person("admin@example.com", nil))
	unlink := func(status int, want, id string) {
		t.Helper()
		c.must(status, want, "DELETE", "/api/v1/account/identities/"+id, nil)
	}
	unlink(204, "", e.link("github"))

	id := e.link("github")
	on := e.mod.webauthn
	e.mod.webauthn = nil
	unlink(409, "last_sign_in_method", id)
	e.mod.webauthn = on

	// The passkey is removed while the unlink waits for the user row: nothing else would be left.
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, sql := range []string{`SELECT 1 FROM auth.users FOR UPDATE`, `DELETE FROM auth.passkeys`} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	status := make(chan int)
	go func() {
		s, _ := c.do("DELETE", "/api/v1/account/identities/"+id, nil)
		status <- s
	}()
	time.Sleep(100 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if s := <-status; s != 409 {
		t.Errorf("unlink next to a passkey removal: %d", s)
	}

	unlink(409, "last_sign_in_method", id) // no passkey
	if n := e.count(`SELECT count(*) FROM auth.identities`); n != 1 {
		t.Errorf("%d linked accounts", n)
	}
}

// A passkey-only account has nothing to unlink, so it gets the reset link; its passkey survives
// and stays the second factor. With a linked account and no password it gets the hint.
func TestForgotPasswordWithPasskey(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) {
		c.Providers = []ProviderConfig{{ID: "github", Label: "GitHub", AuthURL: "https://gh.example/a", TokenURL: "https://gh.example/t", ClientID: "x", ClientSecret: "y"}}
	})
	e.mail.enabled = true
	k := e.newKey()
	codes := e.client().signUp(setupPath, k, person("admin@example.com", nil))["recoveryCodes"].([]any)
	forgot := func() string {
		t.Helper()
		e.resetLimits()
		n := len(e.mail.all())
		e.client().must(200, `"ok"`, "POST", forgotPath, map[string]string{"email": "admin@example.com"})
		return e.waitMail(n + 1)[n].Text
	}

	text := forgot()
	link := resetLinkRe.FindStringSubmatch(text)
	if link == nil {
		t.Fatalf("no link: %q", text)
	}
	e.client().must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": link[1], "password": pw})
	if n := e.count(`SELECT count(*) FROM auth.passkeys`); n != 1 {
		t.Fatalf("%d passkeys after the reset", n)
	}
	for _, second := range []func(*client){
		func(c *client) { c.usePasskey(200, `"ok"`, login2FAPath, k) },
		func(c *client) { c.must(200, `"ok"`, "POST", login2FAPath, map[string]any{"code": codes[0]}) },
	} {
		c := e.client()
		c.must(200, "two_factor_required", "POST", loginPath, adminLogin)
		if c.cookie(sessionCookie) != "" {
			t.Fatal("session before the second factor")
		}
		second(c)
		c.must(200, `"hasPasskey":true`, "GET", "/api/v1/account", nil)
	}

	e.link("github")
	if text := forgot(); !resetLinkRe.MatchString(text) {
		t.Errorf("no link with a password: %q", text)
	}
	e.exec(`UPDATE auth.users SET password_hash = NULL`)
	if text := forgot(); resetLinkRe.MatchString(text) || !strings.Contains(text, "sign in with GitHub or with your passkey.") {
		t.Errorf("hint: %q", text)
	}
	e.mod.webauthn = nil
	if text := forgot(); resetLinkRe.MatchString(text) || !strings.Contains(text, "sign in with GitHub.") {
		t.Errorf("hint without WebAuthn: %q", text)
	}
}

// Whoever signed up with someone else's address keeps the passkey after the owner's reset, so the
// reset must not verify the address. The owner hears why, and an administrator can clear the account.
func TestForgotPasswordOnUnverifiedAccountWithPasskey(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	e.mail.enabled = true
	e.client().signUp(setupPath, e.newKey(), person("admin@example.com", nil))
	squatter, k := e.client(), e.newKey()
	squatter.signUp(registerPath, k, person("victim@example.com", nil))
	// A linked account of the squatter's must not keep the link from the owner either.
	e.exec(`INSERT INTO auth.identities (user_id, provider, subject) SELECT id, 'github', '1' FROM auth.users WHERE email = 'victim@example.com'`)

	mails := len(e.mail.all())
	e.client().must(200, `"ok"`, "POST", forgotPath, map[string]string{"email": "victim@example.com"})
	mail := e.waitMail(mails + 1)[mails].Text
	link := resetLinkRe.FindStringSubmatch(mail)
	if link == nil || !strings.Contains(mail, "someone else may have signed up with your address") {
		t.Fatalf("mail: %q", mail)
	}
	reset := func(token string) {
		t.Helper()
		e.client().must(200, `"ok"`, "POST", "/api/v1/auth/reset-password", map[string]string{"token": token, "password": pw})
		squatter.must(401, "", "GET", "/api/v1/account", nil)
	}
	login := map[string]string{"email": "victim@example.com", "password": pw}
	reset(link[1])
	if n := e.count(`SELECT count(*) FROM auth.identities`); n != 0 {
		t.Errorf("%d linked accounts left", n)
	}
	if e.verified("victim@example.com") != nil {
		t.Error("verified while a passkey from before stays")
	}
	e.client().must(200, "two_factor_required", "POST", loginPath, login)

	url, off, err := e.mod.CLIResetLink(context.Background(), "victim@example.com", true)
	if err != nil || !off {
		t.Fatalf("admin reset: off %v, err %v", off, err)
	}
	reset(resetLinkRe.FindStringSubmatch(url)[1])
	e.client().usePasskey(422, "passkey_rejected", "/api/v1/auth/passkey", k)
	e.client().must(200, `"ok"`, "POST", loginPath, login)
}

// The router checks the session before the body has arrived. A request held open while the account
// is reset must not add a factor, create an API token or move the address afterwards.
func TestHeldRequestAfterReset(t *testing.T) {
	for _, change := range []string{"passkey", "totp", "token", "email"} {
		t.Run(change, func(t *testing.T) {
			e := passkeyEnv(t, nil, nil)
			c := e.setupAdmin()
			path, body := passkeysPath, map[string]any{"name": "Laptop"}
			switch change {
			case "passkey":
				body["passkey"] = e.newKey().create(c.must(200, "", "POST", passkeysPath+"/options", body))
			case "totp":
				path = "/api/v1/account/2fa/enable"
				body = map[string]any{"code": e.secretCode(c.must(200, "", "POST", "/api/v1/account/2fa/setup", nil)["secret"].(string), 0)}
			case "token":
				reg := kernel.NewRegistry()
				_ = reg.Add("uptime", []kernel.Permission{{Key: "uptime.monitors.view", Label: "View", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer}})
				e.mod.SetCatalog(reg, nil)
				path, body = "/api/v1/account/tokens", map[string]any{"name": "CI", "scopes": []string{"uptime.monitors.view"}}
			case "email":
				path, body = "/api/v1/account/email", map[string]any{"email": "intruder@example.com"}
			}
			b, _ := json.Marshal(body)
			r, w := io.Pipe()
			req, _ := http.NewRequest("POST", c.base+path, r)
			req.Header.Set("X-Requested-With", "pulseward")
			status := make(chan int, 1)
			go func() {
				res, err := c.http.Do(req)
				if err != nil {
					status <- 0
					return
				}
				res.Body.Close()
				status <- res.StatusCode
			}()
			w.Write(b[:len(b)-1])
			time.Sleep(200 * time.Millisecond) // past the router's session check

			url, _, err := e.mod.CLIResetLink(context.Background(), "admin@example.com", false)
			if err != nil {
				t.Fatal(err)
			}
			e.client().must(200, `"ok"`, "POST", "/api/v1/auth/reset-password",
				map[string]string{"token": resetLinkRe.FindStringSubmatch(url)[1], "password": pw})
			w.Write(b[len(b)-1:])
			w.Close()
			if s := <-status; s != 401 {
				t.Errorf("answer %d, want 401", s)
			}
			e.client().must(200, `"ok"`, "POST", loginPath, adminLogin)
			if n := e.count(`SELECT (SELECT count(*) FROM auth.passkeys) + (SELECT count(*) FROM auth.totp WHERE enabled_at IS NOT NULL)
				+ (SELECT count(*) FROM auth.api_tokens WHERE revoked_at IS NULL)`); n != 0 {
				t.Errorf("%d factors and tokens", n)
			}
		})
	}
}

func TestCLIResetPasskeys(t *testing.T) {
	for _, totp := range []bool{false, true} {
		e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
		admin := e.setupAdmin()
		if totp {
			e.enableTOTP(admin)
		}
		admin.addKey(e.newKey(), "Laptop")
		admin.addKey(e.newKey(), "Phone")
		e.register("bob").addKey(e.newKey(), "Bob's")
		reset := func(disable2FA bool, totps, codes, passkeys int) {
			t.Helper()
			_, off, err := e.mod.CLIResetLink(context.Background(), "admin@example.com", disable2FA)
			if err != nil || off != disable2FA || !e.audit.hasMeta("auth.password_reset.created", "twoFactorDisabled", disable2FA) {
				t.Fatalf("reset: off %v, err %v", off, err)
			}
			for table, want := range map[string]int{"totp": totps, "recovery_codes": codes, "passkeys": passkeys} {
				if n := e.count(`SELECT count(*) FROM auth.` + table + ` JOIN auth.users u ON u.id = user_id WHERE u.email = 'admin@example.com'`); n != want {
					t.Errorf("disable2FA %v: %d rows in %s, want %d", disable2FA, n, table, want)
				}
			}
		}
		totps := map[bool]int{true: 1}[totp]
		reset(false, totps, 10, 2)
		reset(true, 0, 0, 0)
		if n := e.count(`SELECT count(*) FROM auth.passkeys`); n != 1 {
			t.Errorf("another user's passkeys: %d", n)
		}
		if _, off, err := e.mod.CLIResetLink(context.Background(), "admin@example.com", true); err != nil || off {
			t.Errorf("nothing left to turn off: %v %v", off, err)
		}
	}
}
