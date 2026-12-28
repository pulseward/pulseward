// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
)

const (
	setupPath    = "/api/v1/auth/setup"
	registerPath = "/api/v1/auth/register"
)

func person(email string, more map[string]any) map[string]any {
	b := map[string]any{"name": "Someone", "email": email}
	maps.Copy(b, more)
	return b
}

// signupOptions starts a sign-up at path for the person body describes.
func (c *client) signupOptions(path string, body map[string]any) map[string]any {
	c.t.Helper()
	return c.must(200, `"challenge"`, "POST", path+"/options", body)
}

// signUp does a whole sign-up with k and returns the answer.
func (c *client) signUp(path string, k *softKey, body map[string]any) map[string]any {
	c.t.Helper()
	passkey := k.create(c.signupOptions(path, body))
	return c.must(200, `"status":"ok"`, "POST", path, mergeMaps(body, map[string]any{"passkey": passkey}))
}

func mergeMaps(a, b map[string]any) map[string]any {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

func (e *env) resetLimits() {
	e.mod.byIP, e.mod.byAccount = ratelimit.NewWindow(), ratelimit.NewWindow()
}

func TestSignUpWithPasskey(t *testing.T) {
	e := passkeyEnv(t, map[string]string{"inv1": "Invited@Example.com"}, nil)
	e.mail.enabled = true
	for _, tt := range []struct {
		name, path, email, method string
		invite                    string
		admin                     bool
	}{
		{name: "setup", path: setupPath, email: "Admin@example.com", method: "setup", admin: true},
		{name: "invited", path: registerPath, email: "invited@example.com", method: "passkey", invite: "inv1"},
		{name: "open", path: registerPath, email: "open@example.com", method: "passkey"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			e.mod.cfg.OpenSignup = tt.name == "open"
			mails := len(e.mail.all())
			c, k := e.client(), e.newKey()
			body := person(" "+tt.email+" ", nil)
			if tt.invite != "" {
				body["invite"] = tt.invite
			}
			options := c.signupOptions(tt.path, body)
			u := options["user"].(map[string]any)
			sel := options["authenticatorSelection"].(map[string]any)
			if u["name"] != tt.email || u["displayName"] != "Someone" || sel["residentKey"] != "required" || sel["userVerification"] != "required" {
				t.Errorf("options: %v", options)
			}
			if e.userID(tt.email) != "" {
				t.Fatal("user exists before the passkey does")
			}
			body["passkey"] = k.create(options)
			out := c.must(200, `"status":"ok"`, "POST", tt.path, body)
			codes, _ := out["recoveryCodes"].([]any)
			if len(codes) != 10 {
				t.Fatalf("%d recovery codes", len(codes))
			}

			id := e.userID(tt.email)
			if k.user != b64([]byte(id)) {
				t.Error("the passkey carries another user ID")
			}
			p := e.principal(c)
			if p.UserID != id || p.Method != "passkey" || !p.TwoFactor || p.InstanceAdmin != tt.admin {
				t.Errorf("principal: %+v", p)
			}
			acc := c.must(200, "", "GET", "/api/v1/account", nil)
			if acc["hasPassword"] != false || acc["hasPasskey"] != true || acc["emailVerified"] != tt.admin || acc["instanceAdmin"] != tt.admin || acc["name"] != "Someone" {
				t.Errorf("account: %v", acc)
			}
			if !e.audit.hasMeta("auth.user.created", "method", tt.method) || e.audit.has("auth.passkey.added") {
				t.Error("audit")
			}
			if tt.path == registerPath && !e.audit.hasMeta("auth.user.created", "invited", tt.invite != "") {
				t.Error("invited not audited")
			}
			// Sign-up mails the verification link only, setup nothing.
			if n := len(e.mail.all()) - mails; n != map[bool]int{true: 0, false: 1}[tt.admin] {
				t.Errorf("%d mails", n)
			}

			c.must(204, "", "POST", "/api/v1/auth/logout", nil)
			c.must(401, "unauthenticated", "GET", "/api/v1/account", nil)
			c.usePasskey(200, `"ok"`, passkeyPath, k)
			if p := e.principal(c); p.UserID != id {
				t.Errorf("signed in as %+v", p)
			}
		})
	}
}

// The passkey is named after the device that made it.
func TestSignUpPasskeyName(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	e.setupAdmin()
	for ua, name := range map[string]string{
		"": "Passkey",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36": "Chrome on Linux",
	} {
		c := e.client()
		c.http.Transport = userAgent(ua)
		c.signUp(registerPath, e.newKey(), person(strings.Fields(name)[0]+"@example.com", nil))
		c.must(200, `"name":"`+name+`"`, "GET", passkeysPath, nil)
	}
}

type userAgent string

func (u userAgent) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", string(u))
	return http.DefaultTransport.RoundTrip(r)
}

func TestSignUpCeremonyRefused(t *testing.T) {
	const users = `SELECT count(*) FROM auth.users`
	for _, path := range []string{setupPath, registerPath} {
		e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
		if path == registerPath {
			e.setupAdmin()
		}
		before := e.count(users)
		c := e.client()
		body := person("new@example.com", nil)
		refuse := func(what string, by *client, passkey any) {
			t.Helper()
			status, raw := by.do("POST", path, mergeMaps(body, map[string]any{"passkey": passkey}))
			if status != 422 || !strings.Contains(raw, "passkey_rejected") {
				t.Errorf("%s, %s: %d %s", path, what, status, raw)
			}
			if n := e.count(users); n != before {
				t.Fatalf("%s, %s: a user was created", path, what)
			}
			if by.cookie(sessionCookie) != "" {
				t.Fatalf("%s, %s: a session was created", path, what)
			}
			e.resetLimits()
		}
		for what, spoil := range map[string]func(*softKey){
			"other port":           func(k *softKey) { k.origin = "http://localhost:1" },
			"other RP ID":          func(k *softKey) { k.rpID = "evil.example" },
			"no user verification": func(k *softKey) { k.flags = 0x01 },
		} {
			k := e.newKey()
			spoil(k)
			options := c.signupOptions(path, body)
			cookie := c.cookie(passkeyCookie)
			refuse(what, c, k.create(options))
			c.setCookie(passkeyCookie, cookie)
			refuse("used up by "+what, c, e.newKey().create(options))
		}
		c.signupOptions(path, body)
		refuse("not a passkey", c, "x")
		c.signupOptions(path, body)
		refuse("null", c, nil)
		refuse("another browser", e.client(), e.newKey().create(c.signupOptions(path, body)))
		options := c.signupOptions(path, body)
		e.exec(`UPDATE auth.passkey_challenges SET expires_at = now() - interval '1 second'`)
		refuse("expired", c, e.newKey().create(options))

		// Both options steps never work at once, so the row is moved to the other purpose.
		for _, p := range []string{purposeSetup, purposeRegister, purposeAdd, purposeLogin} {
			if strings.HasSuffix(path, p) {
				continue
			}
			options = c.signupOptions(path, body)
			e.exec(`UPDATE auth.passkey_challenges SET purpose = $1`, p)
			refuse("challenge for "+p, c, e.newKey().create(options))
		}

		options = c.signupOptions(path, body)
		cookie := c.cookie(passkeyCookie)
		body["passkey"] = e.newKey().create(options)
		c.must(200, `"ok"`, "POST", path, body)
		e.exec(`DELETE FROM auth.users WHERE email = 'new@example.com'`)
		again := e.client()
		again.setCookie(passkeyCookie, cookie)
		refuse("replayed", again, body["passkey"])
	}
}

// What refuses a sign-up with a password refuses one with a passkey: before the browser makes the
// passkey, and at the end when it changed in between.
func TestSignUpPasskeyRefusals(t *testing.T) {
	e := passkeyEnv(t, map[string]string{}, nil)
	invites := e.mod.tenancy.(fakeTenancy).invites
	c := e.client()

	c.must(409, "needs_setup", "POST", registerPath+"/options", person("x@example.com", nil))
	late := person("late@example.com", nil)
	late["passkey"] = e.newKey().create(c.signupOptions(setupPath, late))
	e.setupAdmin()
	c.must(409, "already_set_up", "POST", setupPath, late)
	c.must(409, "already_set_up", "POST", setupPath+"/options", person("late@example.com", nil))

	e.mod.cfg.OpenSignup = true
	late = person("late@example.com", nil)
	late["passkey"] = e.newKey().create(c.signupOptions(registerPath, late))
	e.mod.cfg.OpenSignup = false
	const invited = "invited@example.com"
	for _, tt := range []struct {
		name          string
		status        int
		want          string
		body          map[string]any
		before, after func()
	}{
		{"closed", 403, "signup_closed", person("x@example.com", nil),
			func() { e.mod.cfg.OpenSignup = true }, func() { e.mod.cfg.OpenSignup = false }},
		{"invalid invitation", 403, "invalid_invitation", person(invited, map[string]any{"invite": "inv"}),
			func() { invites["inv"] = invited }, func() { delete(invites, "inv") }},
		{"other address", 422, "invited address", person(invited, map[string]any{"invite": "inv"}),
			func() { invites["inv"] = invited }, func() { invites["inv"] = "other@example.com" }},
		{"taken", 422, `"email":"is already registered"`, person("Taken@example.com", nil),
			func() { e.mod.cfg.OpenSignup = true }, func() { e.register("taken") }},
	} {
		e.resetLimits()
		tt.before()
		options := c.signupOptions(registerPath, tt.body)
		tt.after()
		n := e.count(`SELECT count(*) FROM auth.users`)
		want := e.client()
		_, password := want.do("POST", registerPath, mergeMaps(tt.body, map[string]any{"password": pw}))
		status, raw := c.do("POST", registerPath, mergeMaps(tt.body, map[string]any{"passkey": e.newKey().create(options)}))
		if status != tt.status || !strings.Contains(raw, tt.want) || raw != password {
			t.Errorf("%s: %d %s, with a password %s", tt.name, status, raw, password)
		}
		status, raw = c.do("POST", registerPath+"/options", tt.body)
		if status != tt.status || raw != password {
			t.Errorf("%s, options: %d %s", tt.name, status, raw)
		}
		if e.count(`SELECT count(*) FROM auth.users`) != n || e.count(`SELECT count(*) FROM auth.passkeys`) != 0 {
			t.Errorf("%s: a user or passkey was stored", tt.name)
		}
	}

	// A passkey that is registered already leaves no user behind either.
	e.resetLimits()
	k := e.newKey()
	c.signUp(registerPath, k, person("first@example.com", nil))
	second := person("second@example.com", nil)
	second["passkey"] = k.create(c.signupOptions(registerPath, second))
	c.must(409, "passkey_exists", "POST", registerPath, second)
	if e.userID("second@example.com") != "" {
		t.Error("user without a passkey")
	}
}

func TestSignUpFields(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	check := func(path string) {
		t.Helper()
		c := e.client()
		c.must(422, `"password":"must be empty with a passkey"`, "POST", path,
			person("a@example.com", map[string]any{"password": pw, "passkey": map[string]any{}}))
		c.must(422, `"password":"must be at least 12 characters"`, "POST", path, person("a@example.com", nil))
		c.must(422, `"password":"is not allowed here"`, "POST", path+"/options", person("a@example.com", map[string]any{"password": pw}))
		c.must(422, `"passkey":"is not allowed here"`, "POST", path+"/options", person("a@example.com", map[string]any{"passkey": map[string]any{}}))
		c.must(422, `"email":"must be`, "POST", path+"/options", person("nope", nil))
		c.must(422, `"name":"is required"`, "POST", path+"/options", map[string]any{"name": " ", "email": "a@example.com"})
	}
	check(setupPath)
	e.client().must(422, `"invite":"is not allowed here"`, "POST", setupPath+"/options", person("a@example.com", map[string]any{"invite": "x"}))
	e.resetLimits()
	e.setupAdmin()
	check(registerPath)
	if n := e.count(`SELECT count(*) FROM auth.users`); n != 1 {
		t.Errorf("%d users", n)
	}
}

func TestSignUpPasskeysUnavailable(t *testing.T) {
	e := newEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	c := e.client()
	withPasskey := map[string]any{"passkey": map[string]any{"id": "x"}} // name and email are not even looked at
	check := func(path string) {
		t.Helper()
		for range limitSignup.n + 1 { // refused before the limiters
			c.must(404, "passkeys_unavailable", "POST", path, withPasskey)
		}
		c.must(404, "passkeys_unavailable", "POST", path+"/options", person("a@example.com", nil))
		noCSRF := e.client()
		noCSRF.xrw = false
		noCSRF.must(403, "csrf", "POST", path+"/options", person("a@example.com", nil))
	}
	check(setupPath)
	check(registerPath)
	if n := e.count(`SELECT count(*) FROM auth.users`); n != 0 {
		t.Errorf("%d users", n)
	}
	e.setupAdmin()
	e.register("bob")

	on := passkeyEnv(t, nil, nil).client()
	on.xrw = false
	for _, path := range []string{setupPath, registerPath} {
		on.must(403, "csrf", "POST", path+"/options", person("a@example.com", nil))
	}
}

func TestSignUpPasskeyLimit(t *testing.T) {
	e := passkeyEnv(t, nil, func(c *Config) { c.OpenSignup = true })
	c := e.client()
	for _, path := range []string{setupPath, registerPath} {
		for i := range limitSignup.n { // both ways in, one budget
			if i%2 == 0 {
				c.must(422, `"password"`, "POST", path, person("nope", nil))
			} else {
				c.must(422, `"email"`, "POST", path+"/options", person("nope", nil))
			}
		}
		c.must(429, "rate_limited", "POST", path+"/options", person("a@example.com", nil))
		c.must(429, "rate_limited", "POST", path, person("a@example.com", map[string]any{"password": pw}))
	}

	// The finish does not count against it: ten sign-ups go through, the eleventh does not start.
	e.resetLimits()
	e.setupAdmin()
	for i := range limitSignup.n {
		e.client().signUp(registerPath, e.newKey(), person(string(rune('a'+i))+"@example.com", nil))
	}
	c.must(429, "rate_limited", "POST", registerPath+"/options", person("z@example.com", nil))

	// It has the loose limit instead.
	e.resetLimits()
	bad := person("z@example.com", map[string]any{"passkey": "x"})
	for range limitPerIP.n {
		c.must(422, "passkey_rejected", "POST", registerPath, bad)
	}
	c.must(429, "rate_limited", "POST", registerPath, bad)
}
