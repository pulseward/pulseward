// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestPasskeyAvailability(t *testing.T) {
	for base, origin := range map[string]string{
		"https://pulseward.example.com":          "https://pulseward.example.com",
		"https://pulseward.example.com/":         "https://pulseward.example.com",
		"https://pulseward.example.com:8443/sub": "https://pulseward.example.com:8443",
		"https://Pulseward.Example.COM":          "https://pulseward.example.com",
		"https://pulseward.example.com:443":      "https://pulseward.example.com",
		"http://localhost:8080":                  "http://localhost:8080",
		"http://localhost:80":                    "http://localhost",
		"http://pulseward.example.com":           "",
		"http://127.0.0.1:8080":                  "",
		"https://192.0.2.1":                      "",
		"https://[2001:db8::1]":                  "",
		"https://[::1]:8443":                     "",
		"https://intranet":                       "",
		"ftp://pulseward.example.com":            "",
		"":                                       "",
	} {
		m := New(kernel.Deps{Log: slog.New(slog.DiscardHandler)}, fakeTenancy{}, Config{SecretKey: bytes.Repeat([]byte{7}, 32), BaseURL: base})
		if m.passkeyOrigin != origin || (m.webauthn != nil) != (origin != "") {
			t.Errorf("%q: origin %q, available %v, want %q", base, m.passkeyOrigin, m.webauthn != nil, origin)
		}
	}
}

func TestPasskeysUnavailable(t *testing.T) {
	e := newEnv(t, nil, nil) // 127.0.0.1
	c := e.setupAdmin()
	c.must(200, `"passkeyOrigin":""`, "GET", "/api/v1/auth/providers", nil)
	for _, r := range passkeyRoutes {
		c.must(404, "passkeys_unavailable", r[0], r[1], nil)
	}
	e = passkeyEnv(t, nil, nil)
	e.client().must(200, `"passkeyOrigin":"`+e.srv.URL+`"`, "GET", "/api/v1/auth/providers", nil)
}

var passkeyRoutes = [][2]string{{"GET", passkeysPath}, {"POST", passkeysPath + "/options"}, {"POST", passkeysPath},
	{"DELETE", passkeysPath + "/019b0000-0000-7000-8000-000000000000"}}

func TestAddPasskey(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.setupAdmin()
	other := e.client()
	other.must(200, `"ok"`, "POST", "/api/v1/auth/login", adminLogin)
	if e.principal(c).TwoFactor {
		t.Fatal("2FA before the first passkey")
	}
	c.must(200, `"passkeys":[]`, "GET", passkeysPath, nil)
	c.must(422, `"name":"is required"`, "POST", passkeysPath+"/options", map[string]string{"name": " "})

	options := c.must(200, "", "POST", passkeysPath+"/options", map[string]string{"name": "Laptop"})
	sel := options["authenticatorSelection"].(map[string]any)
	if options["rp"].(map[string]any)["id"] != "localhost" || sel["userVerification"] != "required" || sel["residentKey"] != "required" ||
		sel["requireResidentKey"] != true || options["timeout"] != float64(300_000) || options["excludeCredentials"] != nil {
		t.Errorf("options: %v", options)
	}
	laptop := e.newKey()
	out := c.must(201, `"lastUsedAt":null`, "POST", passkeysPath, map[string]any{"name": " Laptop ", "passkey": laptop.create(options)})
	if codes := out["recoveryCodes"].([]any); len(codes) != recoveryCodeCount {
		t.Errorf("%d recovery codes", len(codes))
	}
	if pk := out["passkey"].(map[string]any); pk["name"] != "Laptop" || pk["id"] == "" || pk["createdAt"] == nil {
		t.Errorf("passkey: %v", pk)
	}
	if c.cookie(passkeyCookie) != "" {
		t.Error("challenge cookie left")
	}
	other.must(401, "", "GET", "/api/v1/account", nil)
	if !e.principal(c).TwoFactor {
		t.Error("the adding session does not count as 2FA")
	}
	c.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)

	// A second one is no first factor.
	other = e.client()
	other.must(200, "two_factor_required", "POST", "/api/v1/auth/login", adminLogin)
	other.must(200, `"ok"`, "POST", "/api/v1/auth/login/2fa", map[string]any{"code": out["recoveryCodes"].([]any)[0]})
	options = c.must(200, `"excludeCredentials":[{"type":"public-key","id":"`+b64(laptop.id)+`"`, "POST", passkeysPath+"/options", map[string]string{"name": "Phone"})
	c.must(201, `"recoveryCodes":[]`, "POST", passkeysPath, map[string]any{"name": "Phone", "passkey": e.newKey().create(options)})
	other.must(200, `"hasPasskey":true`, "GET", "/api/v1/account", nil)
	if n := e.count(`SELECT count(*) FROM auth.recovery_codes WHERE used_at IS NULL`); n != 9 {
		t.Errorf("%d recovery codes left, want 9", n)
	}
	list := c.must(200, `"name":"Laptop"`, "GET", passkeysPath, nil)["passkeys"].([]any)
	if len(list) != 2 || list[1].(map[string]any)["name"] != "Phone" {
		t.Errorf("list: %v", list)
	}
}

// With an authenticator app a passkey is not the first factor either.
func TestAddPasskeyNextToTOTP(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.setupAdmin()
	e.enableTOTP(c)
	if codes := c.addKey(e.newKey(), "Laptop")["recoveryCodes"].([]any); len(codes) != 0 {
		t.Errorf("recovery codes replaced: %v", codes)
	}
}

func TestPasskeyCreationRefused(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.setupAdmin()
	begin := func() map[string]any {
		t.Helper()
		return c.must(200, "", "POST", passkeysPath+"/options", map[string]string{"name": "Laptop"})
	}
	refuse := func(what string, by *client, passkey any) {
		t.Helper()
		status, body := by.do("POST", passkeysPath, map[string]any{"name": "Laptop", "passkey": passkey})
		if status != 422 || !strings.Contains(body, "passkey_rejected") {
			t.Errorf("%s: %d %s", what, status, body)
		}
		if n := e.count(`SELECT count(*) FROM auth.passkeys`); n != 0 {
			t.Fatalf("%s: %d passkeys", what, n)
		}
	}
	other := e.client()
	other.must(200, `"ok"`, "POST", "/api/v1/auth/login", adminLogin)

	first := e.newKey().create(begin())
	c.setCookie(passkeyCookie, "")
	refuse("no challenge", c, first)
	for what, spoil := range map[string]func(*softKey){
		"other port":           func(k *softKey) { k.origin = "http://localhost:1" },
		"other host":           func(k *softKey) { k.origin = "https://evil.example" },
		"other RP ID":          func(k *softKey) { k.rpID = "evil.example" },
		"no user verification": func(k *softKey) { k.flags = 0x01 },
	} {
		k := e.newKey()
		options := begin()
		cookie := c.cookie(passkeyCookie)
		spoil(k)
		refuse(what, c, k.create(options))
		// The failed attempt used the challenge up.
		c.setCookie(passkeyCookie, cookie)
		refuse("retry after "+what, c, e.newKey().create(options))
	}
	begin()
	refuse("nothing", c, nil)
	begin()
	refuse("not a passkey", c, "x")

	// Extra members of clientDataJSON are ignored and unsigned, but would be stored.
	options := begin()
	padded := e.newKey().create(options)
	cd, _ := json.Marshal(map[string]any{"type": "webauthn.create", "challenge": options["challenge"], "origin": e.mod.passkeyOrigin,
		"crossOrigin": false, "padding": strings.Repeat("x", 64<<10)})
	padded["response"].(map[string]any)["clientDataJSON"] = b64(cd)
	refuse("oversized", c, padded)

	options = begin()
	stale := e.newKey().create(options)
	begin()
	refuse("challenge of an earlier start", c, stale)

	options = begin()
	e.exec(`UPDATE auth.passkey_challenges SET expires_at = now() - interval '1 second'`)
	refuse("expired", c, e.newKey().create(options))

	options = begin()
	refuse("another browser", other, e.newKey().create(options))
	other.setCookie(passkeyCookie, c.cookie(passkeyCookie))
	refuse("another session of the user", other, e.newKey().create(options))

	// Replay of an accepted answer.
	options = begin()
	cookie := c.cookie(passkeyCookie)
	passkey := e.newKey().create(options)
	c.must(201, "", "POST", passkeysPath, map[string]any{"name": "Laptop", "passkey": passkey})
	e.exec(`DELETE FROM auth.passkeys`)
	c.setCookie(passkeyCookie, cookie)
	refuse("replayed", c, passkey)

	// Starting a ceremony removes expired ones.
	begin()
	e.exec(`UPDATE auth.passkey_challenges SET expires_at = now() - interval '1 second'`)
	begin()
	if n := e.count(`SELECT count(*) FROM auth.passkey_challenges`); n != 1 {
		t.Errorf("%d challenges stored, want 1", n)
	}
}

func TestPasskeyLimits(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.setupAdmin()
	k := e.newKey()
	id := c.addKey(k, "Laptop")["passkey"].(map[string]any)["id"].(string)
	name := map[string]string{"name": "Phone"}

	// The browser refuses a known authenticator; the server does not rely on it.
	options := c.must(200, "", "POST", passkeysPath+"/options", name)
	c.must(409, "passkey_exists", "POST", passkeysPath, map[string]any{"name": "Again", "passkey": k.create(options)})

	e.exec(`UPDATE auth.sessions SET created_at = now() - interval '1 hour'`)
	c.must(403, "reauth_required", "POST", passkeysPath+"/options", name)
	c.must(403, "reauth_required", "DELETE", passkeysPath+"/"+id, nil)
	e.exec(`UPDATE auth.sessions SET created_at = now()`)

	// Nine more, the last of them between options and finish of an eleventh.
	options = c.must(200, "", "POST", passkeysPath+"/options", name)
	e.exec(`INSERT INTO auth.passkeys (user_id, credential_id, credential, name)
		SELECT u.id, int4send(i), '{}', 'k' FROM auth.users u, generate_series(1, 9) i`)
	c.must(409, "too_many_passkeys", "POST", passkeysPath, map[string]any{"name": "Phone", "passkey": e.newKey().create(options)})
	c.must(409, "too_many_passkeys", "POST", passkeysPath+"/options", name)
	if n := e.count(`SELECT count(*) FROM auth.passkeys`); n != 10 {
		t.Errorf("%d passkeys", n)
	}
}

func TestRemovePasskey(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.setupAdmin()
	add := func() string {
		t.Helper()
		return c.addKey(e.newKey(), "Laptop")["passkey"].(map[string]any)["id"].(string)
	}
	remove := func(status int, want, id string) {
		t.Helper()
		c.must(status, want, "DELETE", passkeysPath+"/"+id, nil)
	}
	recoveryCodes := func() int { t.Helper(); return e.count(`SELECT count(*) FROM auth.recovery_codes`) }

	// The last factor, with a password left.
	id := add()
	remove(204, "", id)
	remove(404, "not_found", id)
	remove(404, "not_found", "nope")
	c.must(200, `"twoFactorEnabled":false`, "GET", "/api/v1/account", nil)
	if n := recoveryCodes(); n != 0 {
		t.Errorf("%d recovery codes left", n)
	}

	// The only way in.
	first := add()
	e.exec(`UPDATE auth.users SET password_hash = NULL`)
	remove(409, "last_sign_in_method", first)
	if n := e.count(`SELECT count(*) FROM auth.passkeys`); n != 1 || recoveryCodes() != recoveryCodeCount {
		t.Errorf("refused removal changed something: %d passkeys, %d codes", n, recoveryCodes())
	}
	second := add()
	remove(204, "", first)
	c.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)
	if n := recoveryCodes(); n != recoveryCodeCount {
		t.Errorf("%d recovery codes with a passkey left", n)
	}
	remove(409, "last_sign_in_method", second)
	e.exec(`INSERT INTO auth.identities (user_id, provider, subject) SELECT id, 'okta', 'u-1' FROM auth.users`)
	remove(204, "", second)

	// An authenticator app keeps 2FA on.
	id = add()
	e.enableTOTP(c)
	remove(204, "", id)
	c.must(200, `"twoFactorEnabled":true`, "GET", "/api/v1/account", nil)
	if n := recoveryCodes(); n != recoveryCodeCount {
		t.Errorf("%d recovery codes with TOTP left", n)
	}
}

func TestPasskeysOfOthers(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	reg := kernel.NewRegistry()
	_ = reg.Add("uptime", []kernel.Permission{{Key: "uptime.monitors.view", Label: "View", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer}})
	e.mod.SetCatalog(reg, nil)
	a := e.setupAdmin()
	id := a.addKey(e.newKey(), "Laptop")["passkey"].(map[string]any)["id"].(string)
	b := e.register("bob")
	b.must(200, `"passkeys":[]`, "GET", passkeysPath, nil)
	b.must(404, "not_found", "DELETE", passkeysPath+"/"+id, nil)
	a.must(200, id, "GET", passkeysPath, nil)

	token := a.must(201, "pwt_", "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"*"}})["secret"].(string)
	for _, r := range append(passkeyRoutes, [2]string{"DELETE", passkeysPath + "/" + id}) {
		req, _ := http.NewRequest(r[0], e.srv.URL+r[1], strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 403 || !strings.Contains(string(body), "token_not_allowed") {
			t.Errorf("token: %s %s: %d %s", r[0], r[1], res.StatusCode, body)
		}
	}
	a.must(200, id, "GET", passkeysPath, nil)
}

func TestPasskeyNotices(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	inbox := &inboxRec{}
	e.mod.deps.UserNotify = inbox
	e.mail.enabled = true
	c := e.setupAdmin()
	before := len(e.mail.all())
	id := c.addKey(e.newKey(), "My\nlaptop")["passkey"].(map[string]any)["id"].(string)
	c.must(204, "", "DELETE", passkeysPath+"/"+id, nil)
	mails := e.mail.all()[before:]
	if len(mails) != 2 || len(inbox.notes) != 2 {
		t.Fatalf("mails: %+v, inbox: %+v", mails, inbox.notes)
	}
	if !e.audit.hasMeta("auth.passkey.removed", "two_factor_on", false) {
		t.Error("the audit log does not say that 2FA is off")
	}
	for i, want := range []struct{ action, subject, what string }{
		{"auth.passkey.added", "A passkey was added to your Pulseward account", `named "My laptop" was added`},
		{"auth.passkey.removed", "A passkey was removed from your Pulseward account", `named "My laptop" was removed and two-factor authentication is now off`},
	} {
		if !e.audit.hasMeta(want.action, "name", "My\nlaptop") {
			t.Errorf("no audit event %s with the name", want.action)
		}
		for _, ev := range e.audit.events {
			if ev.Action == want.action && (ev.TargetType != "passkey" || ev.TargetID != id) {
				t.Errorf("audit: %+v", ev)
			}
		}
		if m := mails[i]; m.Subject != want.subject || !strings.Contains(m.Text, want.what) || !strings.Contains(m.Text, "check your passkeys, sessions and API tokens under Account") {
			t.Errorf("mail: %+v", m)
		}
		if n := inbox.notes[i]; n.Title != want.subject || !strings.Contains(n.Body, want.what) || !strings.Contains(n.Body, "check your passkeys, sessions and API tokens.") {
			t.Errorf("inbox: %+v", n)
		}
	}

	c.addKey(e.newKey(), "Phone")
	id = c.addKey(e.newKey(), "Tablet")["passkey"].(map[string]any)["id"].(string)
	c.must(204, "", "DELETE", passkeysPath+"/"+id, nil)
	mails = e.mail.all()
	if text := mails[len(mails)-1].Text; strings.Contains(text, "now off") || !e.audit.hasMeta("auth.passkey.removed", "two_factor_on", true) {
		t.Errorf("another passkey stays: %q", text)
	}
}

// usePasskey has no route of its own; sign-in, second factor and reauth build on it.
func TestUsePasskey(t *testing.T) {
	e := passkeyEnv(t, nil, nil)
	c := e.setupAdmin()
	k := e.newKey()
	id := c.addKey(k, "Laptop")["passkey"].(map[string]any)["id"].(string)
	ctx := t.Context()
	uid := e.userID("admin@example.com")
	use := func(k *softKey) error {
		t.Helper()
		u, err := e.mod.loadPasskeyUser(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		assertion, data, err := e.mod.webauthn.BeginLogin(u)
		if err != nil {
			t.Fatal(err)
		}
		var options map[string]any
		b, _ := json.Marshal(assertion.Response)
		_ = json.Unmarshal(b, &options)
		raw, _ := json.Marshal(k.get(options))
		return e.mod.usePasskey(ctx, uid, *data, raw)
	}
	for what, spoil := range map[string]func(*softKey){
		"signature":            func(k *softKey) { k.badSig = true },
		"origin":               func(k *softKey) { k.origin = "http://localhost:1" },
		"RP ID":                func(k *softKey) { k.rpID = "evil.example" },
		"no user verification": func(k *softKey) { k.flags = 0x01 },
	} {
		bad := *k
		spoil(&bad)
		if err := use(&bad); err != errPasskeyRejected {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := use(e.newKey()); err != errPasskeyUnknown {
		t.Errorf("unknown credential: %v", err)
	}
	c.must(200, `"lastUsedAt":null`, "GET", passkeysPath, nil)
	k.count = 7
	if err := use(k); err != nil {
		t.Fatal(err)
	}
	c.must(200, `"lastUsedAt":"`, "GET", passkeysPath, nil)
	if n := e.count(`SELECT (credential->'authenticator'->>'signCount')::int FROM auth.passkeys`); n != 7 {
		t.Errorf("stored counter %d", n)
	}
	k.count = 3 // a counter going backwards is logged, not refused
	if err := use(k); err != nil {
		t.Errorf("lower counter: %v", err)
	}
	// Removed between the check and the update.
	u, _ := e.mod.loadPasskeyUser(ctx, uid)
	c.must(204, "", "DELETE", passkeysPath+"/"+id, nil)
	if err := e.mod.passkeyUsed(ctx, uid, &u.creds[0]); err != errPasskeyUnknown {
		t.Errorf("removed passkey: %v", err)
	}
}

// Library errors carry the challenge and the origin in DevInfo: neither may reach the log.
func TestPasskeyRefusalLog(t *testing.T) {
	var buf bytes.Buffer
	m := &Module{deps: kernel.Deps{Log: slog.New(slog.NewJSONHandler(&buf, nil))}}
	err := protocol.ErrChallengeMismatch.WithInfo("secret-challenge")
	if got := m.passkeyRefused("u-1", err); got != errPasskeyRejected {
		t.Errorf("error: %v", got)
	}
	if log := buf.String(); !strings.Contains(log, "challenge_mismatch") || !strings.Contains(log, "u-1") || strings.Contains(log, "secret-challenge") {
		t.Errorf("log: %s", log)
	}
}
