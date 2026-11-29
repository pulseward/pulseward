// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// fakeIdP is a minimal OIDC provider: discovery (at issuerPath), JWKS and a token endpoint that
// checks PKCE and returns an RS256 ID token with the claims set on the struct.
type fakeIdP struct {
	srv        *httptest.Server
	key        *rsa.PrivateKey
	clientID   string
	issuerPath string // "" or e.g. "/common/v2.0" (Microsoft style)
	discIssuer string // issuer reported by discovery; default the issuer URL

	mu     sync.Mutex
	codes  map[string][2]string // code -> {challenge, nonce}
	claims map[string]any       // extra claims of the next ID token (sub, email, ...)
}

func newFakeIdP(t *testing.T, issuerPath string) *fakeIdP {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &fakeIdP{key: key, clientID: "client-1", issuerPath: issuerPath, codes: map[string][2]string{}}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("GET "+issuerPath+"/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		iss := f.discIssuer
		if iss == "" {
			iss = f.issuer()
		}
		json.NewEncoder(w).Encode(map[string]any{"issuer": iss, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		enc := base64.RawURLEncoding
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": enc.EncodeToString(key.N.Bytes()), "e": enc.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		c, ok := f.codes[r.Form.Get("code")]
		delete(f.codes, r.Form.Get("code"))
		claims := map[string]any{"iss": f.issuer(), "aud": f.clientID, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "nonce": c[1]}
		for k, v := range f.claims {
			claims[k] = v
		}
		f.mu.Unlock()
		if !ok || oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) != c[0] {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": f.sign(claims)})
	})
	return f
}

func (f *fakeIdP) issuer() string { return f.srv.URL + f.issuerPath }

func (f *fakeIdP) sign(claims map[string]any) string {
	enc := base64.RawURLEncoding
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	p, _ := json.Marshal(claims)
	in := enc.EncodeToString(h) + "." + enc.EncodeToString(p)
	sum := sha256.Sum256([]byte(in))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	return in + "." + enc.EncodeToString(sig)
}

// signIn runs start + callback for c as if the user approved at the IdP, and returns the final Location.
func (f *fakeIdP) signIn(t *testing.T, c *client, provider, query string, claims map[string]any) string {
	t.Helper()
	status, loc := c.do("GET", "/api/v1/auth/oauth/"+provider+"/start?"+query, nil)
	if status != http.StatusFound || !strings.HasPrefix(loc, f.srv.URL+"/authorize") {
		t.Fatalf("start: %d %s", status, loc)
	}
	u, _ := url.Parse(loc)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("redirect_uri") != c.base+"/api/v1/auth/oauth/"+provider+"/callback" {
		t.Fatalf("authorize URL: %s", loc)
	}
	f.mu.Lock()
	f.codes["code-1"] = [2]string{q.Get("code_challenge"), q.Get("nonce")}
	f.claims = claims
	f.mu.Unlock()
	status, loc = c.do("GET", "/api/v1/auth/oauth/"+provider+"/callback?code=code-1&state="+url.QueryEscape(q.Get("state")), nil)
	if status != http.StatusFound {
		t.Fatalf("callback: %d %s", status, loc)
	}
	return loc
}

func TestOIDC(t *testing.T) {
	idp := newFakeIdP(t, "")
	e := newEnv(t, map[string]string{"inv1": "new@example.com"}, func(c *Config) {
		c.Providers = []ProviderConfig{{ID: "okta", Label: "Okta", Issuer: idp.issuer(), ClientID: idp.clientID, ClientSecret: "s"}}
	})
	e.client().must(200, `"providers":[{"id":"okta","label":"Okta"}]`, "GET", "/api/v1/auth/providers", nil)
	if s, loc := e.client().do("GET", "/api/v1/auth/oauth/nope/start", nil); s != 302 || loc != "/login?error=unknown_provider" {
		t.Fatalf("unknown provider: %d %s", s, loc)
	}
	admin := e.setupAdmin()
	newUser := map[string]any{"sub": "u-1", "email": "new@example.com", "email_verified": true, "name": "New"}

	// Sign-up closed without an invitation.
	if loc := idp.signIn(t, e.client(), "okta", "", newUser); loc != "/login?error=signup_closed" {
		t.Fatalf("closed sign-up: %s", loc)
	}
	// Unverified email never creates a user.
	if loc := idp.signIn(t, e.client(), "okta", "invite=inv1", map[string]any{"sub": "u-1", "email": "new@example.com"}); loc != "/login?error=email_unverified" {
		t.Fatalf("unverified: %s", loc)
	}
	// Invitation carried through the state; unsafe redirect replaced by "/".
	c := e.client()
	if loc := idp.signIn(t, c, "okta", "invite=inv1&redirect=//evil.example", newUser); loc != "/" {
		t.Fatalf("invited sign-up: %s", loc)
	}
	c.must(200, `"email":"new@example.com"`, "GET", "/api/v1/account", nil)
	c.must(200, `"emailVerified":true`, "GET", "/api/v1/account", nil) // the provider verified it
	c.must(200, `"provider":"okta"`, "GET", "/api/v1/account/identities", nil)

	// Known identity signs in.
	c2 := e.client()
	if loc := idp.signIn(t, c2, "okta", "redirect=/acme/web", newUser); loc != "/acme/web" {
		t.Fatalf("known identity: %s", loc)
	}
	c2.must(200, `"name":"New"`, "GET", "/api/v1/account", nil)
	c2.must(200, `"method":"oauth:okta"`, "GET", "/api/v1/account/sessions", nil)

	// Unknown identity with an existing user's email: never auto-linked.
	if loc := idp.signIn(t, e.client(), "okta", "", map[string]any{"sub": "u-2", "email": "ADMIN@example.com", "email_verified": true}); loc != "/login?error=account_exists" {
		t.Fatalf("existing email: %s", loc)
	}
	// Linking from the signed-in admin.
	if loc := idp.signIn(t, admin, "okta", "link=1&redirect=/account/linked", map[string]any{"sub": "u-2", "email": "admin@corp.example"}); loc != "/account/linked" {
		t.Fatalf("link: %s", loc)
	}
	admin.must(200, `"email":"admin@corp.example"`, "GET", "/api/v1/account/identities", nil)
	if !e.audit.has("auth.identity.linked") {
		t.Error("audit missing")
	}
	// Linking an identity that belongs to someone else.
	if loc := idp.signIn(t, admin, "okta", "link=1&redirect=/account/linked", newUser); loc != "/account/linked?error=identity_in_use" {
		t.Fatalf("link taken: %s", loc)
	}

	// 2FA applies to OAuth sign-in too.
	setup := admin.must(200, "", "POST", "/api/v1/account/2fa/setup", nil)
	admin.must(200, "", "POST", "/api/v1/account/2fa/enable", map[string]string{"code": e.secretCode(setup["secret"].(string), 0)})
	c3 := e.client()
	if loc := idp.signIn(t, c3, "okta", "redirect=/x", map[string]any{"sub": "u-2"}); loc != "/login/2fa?redirect=%2Fx" {
		t.Fatalf("2fa: %s", loc)
	}
	if c3.cookie(sessionCookie) != "" || c3.cookie(twoFactorCookie) == "" {
		t.Fatal("OAuth sign-in bypassed 2FA")
	}
	c3.must(200, `"ok"`, "POST", "/api/v1/auth/login/2fa", map[string]string{"code": e.secretCode(setup["secret"].(string), 1)})
	c3.must(200, `"method":"oauth:okta"`, "GET", "/api/v1/account/sessions", nil) // the method survives the 2FA step

	// A disabled user cannot sign in with OAuth either.
	e.pool.Exec(context.Background(), `UPDATE auth.users SET disabled_at = now() WHERE email = 'new@example.com'`)
	if loc := idp.signIn(t, e.client(), "okta", "", newUser); loc != "/login?error=account_disabled" {
		t.Fatalf("disabled: %s", loc)
	}

	// Tampered state.
	s, loc := e.client().do("GET", "/api/v1/auth/oauth/okta/callback?code=x&state=forged", nil)
	if s != 302 || loc != "/login?error=oauth_failed" {
		t.Fatalf("forged state: %d %s", s, loc)
	}
}

// TestOAuthVerifiesEmail: a provider asserting the account's own address as verified verifies it;
// another address or an unverified one does not.
func TestOAuthVerifiesEmail(t *testing.T) {
	idp := newFakeIdP(t, "")
	e := newEnv(t, nil, func(c *Config) {
		c.OpenSignup = true
		c.Providers = []ProviderConfig{{ID: "okta", Label: "Okta", Issuer: idp.issuer(), ClientID: idp.clientID, ClientSecret: "s"}}
	})
	e.setupAdmin()
	u := e.client()
	u.must(200, `"ok"`, "POST", "/api/v1/auth/register", map[string]string{"name": "U", "email": "u@example.com", "password": pw})
	if loc := idp.signIn(t, u, "okta", "link=1&redirect=/account/linked", map[string]any{"sub": "v-1", "email": "other@example.com", "email_verified": true}); loc != "/account/linked" {
		t.Fatalf("link: %s", loc)
	}
	u.must(200, `"emailVerified":false`, "GET", "/api/v1/account", nil)
	if loc := idp.signIn(t, e.client(), "okta", "", map[string]any{"sub": "v-1", "email": "u@example.com"}); loc != "/" {
		t.Fatalf("sign-in: %s", loc)
	}
	u.must(200, `"emailVerified":false`, "GET", "/api/v1/account", nil) // not asserted as verified
	if loc := idp.signIn(t, e.client(), "okta", "", map[string]any{"sub": "v-1", "email": "U@example.com", "email_verified": true}); loc != "/" {
		t.Fatalf("sign-in: %s", loc)
	}
	u.must(200, `"emailVerified":true`, "GET", "/api/v1/account", nil)
}

func TestMicrosoftIssuer(t *testing.T) {
	idp := newFakeIdP(t, "/common/v2.0")
	idp.discIssuer = idp.srv.URL + "/{tenantid}/v2.0"
	e := newEnv(t, nil, func(c *Config) {
		c.OpenSignup = true
		c.Providers = []ProviderConfig{{ID: "microsoft", Label: "Microsoft", Issuer: idp.issuer(), IssuerTemplate: idp.srv.URL + "/{tid}/v2.0",
			ClientID: idp.clientID, ClientSecret: "s"}}
	})
	e.setupAdmin()
	bad := map[string]any{"sub": "m-1", "tid": "t1", "iss": idp.srv.URL + "/t2/v2.0", "email": "m@example.com", "email_verified": true}
	if loc := idp.signIn(t, e.client(), "microsoft", "", bad); loc != "/login?error=oauth_failed" {
		t.Fatalf("wrong tenant issuer accepted: %s", loc)
	}
	// Microsoft sends no email_verified; xms_edov marks a verified domain owner.
	good := map[string]any{"sub": "m-1", "tid": "t1", "iss": idp.srv.URL + "/t1/v2.0", "email": "m@example.com", "xms_edov": true}
	c := e.client()
	if loc := idp.signIn(t, c, "microsoft", "", good); loc != "/" {
		t.Fatalf("valid tenant issuer: %s", loc)
	}
	c.must(200, `"email":"m@example.com"`, "GET", "/api/v1/account", nil)
}

// A specific tenant gets the strict issuer check: tokens from other tenants are rejected.
func TestMicrosoftSingleTenant(t *testing.T) {
	idp := newFakeIdP(t, "/t1/v2.0")
	e := newEnv(t, nil, func(c *Config) {
		c.OpenSignup = true
		c.Providers = []ProviderConfig{{ID: "microsoft", Label: "Microsoft", Issuer: idp.issuer(), ClientID: idp.clientID, ClientSecret: "s"}}
	})
	e.setupAdmin()
	other := map[string]any{"sub": "m-1", "tid": "t2", "iss": idp.srv.URL + "/t2/v2.0", "email": "m@example.com", "xms_edov": true}
	if loc := idp.signIn(t, e.client(), "microsoft", "", other); loc != "/login?error=oauth_failed" {
		t.Fatalf("token from another tenant accepted: %s", loc)
	}
	own := map[string]any{"sub": "m-1", "tid": "t1", "email": "m@example.com", "xms_edov": true}
	if loc := idp.signIn(t, e.client(), "microsoft", "", own); loc != "/" {
		t.Fatalf("own tenant: %s", loc)
	}
}

func TestGitHub(t *testing.T) {
	mux := http.NewServeMux()
	gh := httptest.NewServer(mux)
	t.Cleanup(gh.Close)
	var challenge string
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) != challenge {
			http.Error(w, "bad verifier", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"gho","token_type":"bearer"}`))
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":42,"login":"octo","name":"","avatar_url":"https://avatars.example/42"}`))
	})
	mux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"email":"old@example.com","primary":false,"verified":true},{"email":"octo@example.com","primary":true,"verified":true}]`))
	})
	e := newEnv(t, nil, func(c *Config) {
		c.OpenSignup = true
		c.Providers = []ProviderConfig{{ID: "github", Label: "GitHub", ClientID: "id", ClientSecret: "s",
			AuthURL: gh.URL + "/authorize", TokenURL: gh.URL + "/token", APIBase: gh.URL}}
	})
	e.setupAdmin()
	c := e.client()
	_, loc := c.do("GET", "/api/v1/auth/oauth/github/start", nil)
	u, _ := url.Parse(loc)
	challenge = u.Query().Get("code_challenge")
	if _, loc = c.do("GET", "/api/v1/auth/oauth/github/callback?code=x&state="+url.QueryEscape(u.Query().Get("state")), nil); loc != "/" {
		t.Fatalf("github callback: %s", loc)
	}
	c.must(200, `"email":"octo@example.com","name":"octo","avatarUrl":"https://avatars.example/42"`, "GET", "/api/v1/account", nil)
	var subject string
	e.pool.QueryRow(context.Background(), `SELECT subject FROM auth.identities WHERE provider = 'github'`).Scan(&subject)
	if subject != "42" {
		t.Fatalf("subject %q", subject)
	}
}
