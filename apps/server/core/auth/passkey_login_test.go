// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

const (
	loginPath    = "/api/v1/auth/login"
	passkeyPath  = "/api/v1/auth/passkey"
	login2FAPath = "/api/v1/auth/login/2fa"
	reauthPath   = "/api/v1/account/reauth"
)

// ceremonies are the routes that take an assertion, by purpose. Each starts at <path>/options.
var ceremonies = map[string]string{purposeLogin: passkeyPath, purposeSecondFactor: login2FAPath, purposeReauth: reauthPath}

func (c *client) passkeyOptions(path string) map[string]any {
	c.t.Helper()
	return c.must(200, `"challenge"`, "POST", path+"/options", nil)
}

// usePasskey does a whole ceremony with k.
func (c *client) usePasskey(status int, want, path string, k *softKey) {
	c.t.Helper()
	c.must(status, want, "POST", path, map[string]any{"passkey": k.get(c.passkeyOptions(path))})
}

// failedSignIns counts the audited failures with this method and reason.
func (e *env) failedSignIns(method, reason string) (n int) {
	e.audit.mu.Lock()
	defer e.audit.mu.Unlock()
	for _, ev := range e.audit.events {
		if ev.Action == "auth.user.sign_in_failed" && ev.Meta["method"] == method && ev.Meta["reason"] == reason {
			n++
		}
	}
	return n
}

func TestPasskeySignIn(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	admin := e.setupAdmin()
	k := e.newKey()
	admin.addKey(k, "Laptop")
	signIn := func() {
		t.Helper()
		c := e.client()
		options := c.passkeyOptions(passkeyPath)
		if options["rpId"] != "localhost" || options["userVerification"] != "required" || options["allowCredentials"] != nil {
			t.Errorf("options: %v", options)
		}
		c.must(200, `"status":"ok"`, "POST", passkeyPath, map[string]any{"passkey": k.get(options)})
		if p := e.principal(c); p.Method != "passkey" || !p.TwoFactor || p.UserID != e.userID("admin@example.com") {
			t.Errorf("principal: %+v", p)
		}
		if c.cookie(passkeyCookie) != "" || c.cookie(twoFactorCookie) != "" {
			t.Error("cookies left")
		}
	}
	admin.must(200, `"lastUsedAt":null`, "GET", passkeysPath, nil)
	k.count = 5
	signIn()
	admin.must(200, `"lastUsedAt":"`, "GET", passkeysPath, nil)
	if !e.audit.hasMeta("auth.user.signed_in", "method", "passkey") {
		t.Error("sign-in not audited")
	}
	k.count = 2 // a counter going backwards is no reason to refuse
	signIn()
	e.enableTOTP(admin)
	signIn() // no code asked
}

func TestPasskeyAssertionRefused(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	c := e.setupAdmin()
	k := e.newKey()
	codes := c.addKey(k, "Laptop")["recoveryCodes"].([]any)
	// Both clients are signed in and have a pending sign-in, so each can do every ceremony.
	c.must(200, "two_factor_required", "POST", loginPath, adminLogin)
	other := e.client()
	other.must(200, "two_factor_required", "POST", loginPath, adminLogin)
	other.must(200, `"ok"`, "POST", login2FAPath, map[string]any{"code": codes[0]})
	other.must(200, "two_factor_required", "POST", loginPath, adminLogin)
	bobsKey := e.newKey()
	bob := e.register("bob")
	bob.addKey(bobsKey, "Phone")

	const sessions = `SELECT count(*) FROM auth.sessions`
	before := e.count(sessions)
	for purpose, path := range ceremonies {
		refuse := func(what string, by *client, passkey any) {
			t.Helper()
			status, body := by.do("POST", path, map[string]any{"passkey": passkey})
			if status != 422 || !strings.Contains(body, "passkey_rejected") {
				t.Errorf("%s, %s: %d %s", purpose, what, status, body)
			}
			if wantUnknown := strings.HasPrefix(what, "unknown"); wantUnknown != strings.Contains(body, "not registered here") {
				t.Errorf("%s, %s: %s", purpose, what, body)
			}
			if n := e.count(sessions); n != before {
				t.Fatalf("%s, %s: a session was created", purpose, what)
			}
			if n := e.count(`SELECT count(*) FROM auth.sessions WHERE reauth_at IS NOT NULL`); n != 0 {
				t.Fatalf("%s, %s: a session was confirmed", purpose, what)
			}
			if n := e.count(`SELECT count(*) FROM auth.passkeys WHERE last_used_at IS NOT NULL`); n != 0 {
				t.Fatalf("%s, %s: a passkey counts as used", purpose, what)
			}
			e.mod.byIP, e.mod.byAccount = ratelimit.NewWindow(), ratelimit.NewWindow()
		}
		for what, spoil := range map[string]func(*softKey){
			"other port":           func(k *softKey) { k.origin = "http://localhost:1" },
			"other host":           func(k *softKey) { k.origin = "https://evil.example" },
			"other RP ID":          func(k *softKey) { k.rpID = "evil.example" },
			"no user verification": func(k *softKey) { k.flags = 0x01 },
			"bad signature":        func(k *softKey) { k.badSig = true },
			"other user handle":    func(k *softKey) { k.user = bobsKey.user },
		} {
			bad := *k
			spoil(&bad)
			options := c.passkeyOptions(path)
			cookie := c.cookie(passkeyCookie)
			refuse(what, c, bad.get(options))
			c.setCookie(passkeyCookie, cookie)
			refuse("used up by "+what, c, k.get(options))
		}

		c.passkeyOptions(path)
		refuse("nothing", c, "x")
		unknown := e.newKey()
		unknown.user = k.user
		refuse("unknown credential", c, unknown.get(c.passkeyOptions(path)))
		if purpose != purposeLogin { // there it signs Bob in
			refuse("unknown: passkey of another user", c, bobsKey.get(c.passkeyOptions(path)))
		}

		options := c.passkeyOptions(path)
		e.exec(`UPDATE auth.passkey_challenges SET expires_at = now() - interval '1 second'`)
		refuse("expired", c, k.get(options))

		refuse("another browser", other, k.get(c.passkeyOptions(path)))
		c.setCookie(passkeyCookie, "")
		stale := c.passkeyOptions(path)
		c.passkeyOptions(path)
		refuse("challenge of an earlier start", c, k.get(stale))

		for p, from := range ceremonies {
			if p != purpose {
				refuse("challenge for "+p, c, k.get(c.passkeyOptions(from)))
			}
		}
	}

	// Refused passkeys left the pending sign-in alone. Accepted answers do not work twice.
	for purpose, path := range ceremonies {
		options := c.passkeyOptions(path)
		cookie := c.cookie(passkeyCookie)
		answer := map[string]any{"passkey": k.get(options)}
		c.must(200, `"ok"`, "POST", path, answer)
		c.must(200, "two_factor_required", "POST", loginPath, adminLogin)
		n := e.count(sessions)
		c.setCookie(passkeyCookie, cookie)
		c.must(422, "passkey_rejected", "POST", path, answer)
		if e.count(sessions) != n {
			t.Errorf("%s: replayed answer gave a session", purpose)
		}
	}
}

func TestPasskeySignInDisabled(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	admin := e.setupAdmin()
	k := e.newKey()
	admin.addKey(k, "Laptop")
	c := e.client()
	c.must(200, "two_factor_required", "POST", loginPath, adminLogin)
	e.exec(`UPDATE auth.users SET disabled_at = now()`)
	c.usePasskey(403, "account_disabled", passkeyPath, k)
	c.usePasskey(403, "account_disabled", login2FAPath, k)
	if c.cookie(sessionCookie) != "" || e.count(`SELECT count(*) FROM auth.sessions`) != 1 {
		t.Error("a disabled user got a session")
	}
}

func TestPasskeySecondFactor(t *testing.T) {
	idp := newFakeIdP(t, "")
	e := passkeyEnv(t, nil, func(c *Config) {
		c.Providers = []ProviderConfig{{ID: "okta", Label: "Okta", Issuer: idp.issuer(), ClientID: idp.clientID, ClientSecret: "s"}}
	})
	admin := e.setupAdmin()
	e.exec(`INSERT INTO auth.identities (user_id, provider, subject) SELECT id, 'okta', 'u-1' FROM auth.users`)
	k := e.newKey()
	codes := admin.addKey(k, "Laptop")["recoveryCodes"].([]any)
	for method, first := range map[string]func(*client){
		"password": func(c *client) { c.must(200, "two_factor_required", "POST", loginPath, adminLogin) },
		"oauth:okta": func(c *client) {
			if loc := idp.signIn(t, c, "okta", "", map[string]any{"sub": "u-1"}); !strings.HasPrefix(loc, "/login/2fa") {
				t.Fatalf("redirect: %s", loc)
			}
		},
	} {
		finish := func(second func(*client)) {
			t.Helper()
			c := e.client()
			first(c)
			if c.cookie(sessionCookie) != "" {
				t.Fatalf("%s: session before the second factor", method)
			}
			c.must(200, `{"passkey":true,"totp":false}`, "GET", login2FAPath, nil)
			second(c)
			if p := e.principal(c); p.Method != method || !p.TwoFactor {
				t.Errorf("%s: principal %+v", method, p)
			}
			c.must(401, "two_factor_expired", "GET", login2FAPath, nil) // used up
		}
		finish(func(c *client) {
			options := c.passkeyOptions(login2FAPath)
			if allowed := options["allowCredentials"].([]any); len(allowed) != 1 || allowed[0].(map[string]any)["id"] != b64(k.id) || options["userVerification"] != "required" {
				t.Errorf("options: %v", options)
			}
			c.must(200, `"ok"`, "POST", login2FAPath, map[string]any{"passkey": k.get(options)})
		})
		finish(func(c *client) {
			c.must(200, `"ok"`, "POST", login2FAPath, map[string]any{"code": codes[0]})
			codes = codes[1:]
		})
	}
}

func TestSecondFactors(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	admin := e.setupAdmin()
	e.client().must(401, "two_factor_expired", "GET", login2FAPath, nil)
	e.client().must(401, "two_factor_expired", "POST", login2FAPath+"/options", nil)
	e.client().must(401, "two_factor_expired", "POST", login2FAPath, map[string]any{"passkey": map[string]any{}})

	secret, _ := e.enableTOTP(admin)
	c := e.client()
	c.must(200, "two_factor_required", "POST", loginPath, adminLogin)
	c.must(200, `{"passkey":false,"totp":true}`, "GET", login2FAPath, nil)
	c.must(422, "passkey_rejected", "POST", login2FAPath+"/options", nil)
	k := e.newKey()
	admin.addKey(k, "Laptop")
	c.must(200, `{"passkey":true,"totp":true}`, "GET", login2FAPath, nil)

	// Wrong codes lock codes only, in every counter.
	for range maxCodeFailures {
		c.must(422, `"code":"is wrong"`, "POST", login2FAPath, map[string]string{"code": "wrong-code"})
	}
	right := map[string]string{"code": e.secretCode(secret, 1)}
	c.must(429, "rate_limited", "POST", login2FAPath, right)
	admin.must(429, "Too many wrong codes", "POST", reauthPath, right)
	c.usePasskey(200, `"ok"`, login2FAPath, k)
	admin.usePasskey(200, `"ok"`, reauthPath, k)
}

func TestPasskeyReauth(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	reg := kernel.NewRegistry()
	_ = reg.Add("uptime", []kernel.Permission{{Key: "uptime.monitors.view", Label: "View", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer}})
	e.mod.SetCatalog(reg, nil)
	c := e.setupAdmin()
	c.must(422, "passkey_rejected", "POST", reauthPath+"/options", nil) // no passkey yet
	k := e.newKey()
	c.addKey(k, "Laptop")
	token := c.must(201, "pwt_", "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"*"}})["secret"].(string)
	other := e.client()
	other.usePasskey(200, `"ok"`, passkeyPath, k)

	e.exec(`UPDATE auth.sessions SET created_at = now() - interval '1 hour'`)
	name := map[string]string{"name": "Phone"}
	c.must(403, "reauth_required", "POST", passkeysPath+"/options", name)
	c.must(422, `"code":"is required"`, "POST", reauthPath, map[string]string{"password": pw})

	options := c.passkeyOptions(reauthPath)
	other.setCookie(passkeyCookie, c.cookie(passkeyCookie))
	other.must(422, "passkey_rejected", "POST", reauthPath, map[string]any{"passkey": k.get(options)})
	other.must(403, "reauth_required", "POST", passkeysPath+"/options", name)

	c.must(200, `"ok"`, "POST", reauthPath, map[string]any{"passkey": k.get(options)})
	c.must(200, `"challenge"`, "POST", passkeysPath+"/options", name)
	other.must(403, "reauth_required", "POST", passkeysPath+"/options", name)

	req, _ := http.NewRequest("POST", e.srv.URL+reauthPath+"/options", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Errorf("API token: %d", res.StatusCode)
	}
}

func TestPasskeyRoutesGuarded(t *testing.T) {
	public := []string{passkeyPath + "/options", passkeyPath, login2FAPath + "/options"}
	for _, e := range []*env{passkeyEnv(t, nil, nil), newEnv(t, nil, nil)} {
		c := e.client()
		c.xrw = false
		for _, path := range public {
			c.must(403, "csrf", "POST", path, map[string]any{})
		}
	}

	// Without WebAuthn the account keeps its second factor, minus the passkey.
	e := newEnv(t, nil, nil)
	c := e.setupAdmin()
	for _, path := range append(public, reauthPath+"/options") {
		c.must(404, "passkeys_unavailable", "POST", path, map[string]any{})
	}
	withPasskey := map[string]any{"passkey": map[string]any{"id": "x"}}
	for _, path := range []string{login2FAPath, reauthPath} {
		c.must(404, "passkeys_unavailable", "POST", path, withPasskey)
	}
	c.must(200, `"ok"`, "POST", reauthPath, map[string]string{"password": pw})
	secret, codes := e.enableTOTP(c)
	e.exec(`INSERT INTO auth.passkeys (user_id, credential_id, credential, name) SELECT id, '\x01', '{}', 'Laptop' FROM auth.users`)
	pending := e.client()
	for _, code := range []any{codes[0], e.secretCode(secret, 1)} {
		pending.must(200, "two_factor_required", "POST", loginPath, adminLogin)
		pending.must(200, `{"passkey":false,"totp":true}`, "GET", login2FAPath, nil)
		pending.must(200, `"ok"`, "POST", login2FAPath, map[string]any{"code": code})
	}
	c.must(200, `"ok"`, "POST", reauthPath, map[string]any{"code": codes[1]})
	e.exec(`UPDATE auth.totp SET last_step = 0`) // each time step counts once
	c.must(200, `"ok"`, "POST", reauthPath, map[string]any{"code": e.secretCode(secret, 1)})
}

func TestPasskeyFailuresAudited(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	k := e.newKey()
	e.setupAdmin().addKey(k, "Laptop")
	bad := *k
	bad.badSig = true
	unknown := e.newKey()
	unknown.user = k.user
	c := e.client()

	c.usePasskey(422, "not registered here", passkeyPath, unknown)
	if e.audit.has("auth.user.sign_in_failed") {
		t.Error("unknown credential audited")
	}
	c.usePasskey(422, "passkey_rejected", passkeyPath, &bad)
	if n := e.failedSignIns("passkey", "bad_passkey"); n != 1 {
		t.Errorf("%d failed passkey sign-ins audited, want 1", n)
	}
	c.must(200, "two_factor_required", "POST", loginPath, adminLogin)
	for _, k := range []*softKey{unknown, &bad} {
		c.usePasskey(422, "passkey_rejected", login2FAPath, k)
	}
	if n := e.failedSignIns("password", "wrong_second_factor"); n != 2 {
		t.Errorf("%d failed second factors audited, want 2", n)
	}
	for _, ev := range e.audit.events {
		if ev.Action == "auth.user.sign_in_failed" && ev.TargetID != e.userID("admin@example.com") {
			t.Errorf("audit: %+v", ev)
		}
	}
	c.usePasskey(200, `"ok"`, login2FAPath, k)
}

// One account cannot be signed in to without limit, whatever the number of sources.
func TestPasskeySignInLimit(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	k := e.newKey()
	e.setupAdmin().addKey(k, "Laptop")
	c := e.client()
	for range limitPerEmail.n {
		c.usePasskey(200, `"ok"`, passkeyPath, k)
	}
	c.usePasskey(429, "rate_limited", passkeyPath, k)
}
