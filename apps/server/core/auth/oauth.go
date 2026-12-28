// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// ProviderConfig is one OAuth/OIDC sign-in provider.
type ProviderConfig struct {
	ID, Label              string
	ClientID, ClientSecret string
	// OIDC providers: discovery issuer. Empty for GitHub (plain OAuth2).
	Issuer string
	// IssuerTemplate (Microsoft multi-tenant endpoints): the token's iss must equal this with
	// {tid} replaced by the token's tid claim, instead of the discovery issuer.
	IssuerTemplate string
	// GitHub only; overridable for tests.
	AuthURL, TokenURL, APIBase string
}

var providerIDRe = regexp.MustCompile(`^[a-z0-9]+$`)

func providersFromEnv() ([]ProviderConfig, error) {
	var out []ProviderConfig
	add := func(pc ProviderConfig, env string) error {
		pc.ClientID = os.Getenv(env + "_CLIENT_ID")
		pc.ClientSecret = os.Getenv(env + "_CLIENT_SECRET")
		if pc.ClientID == "" && pc.ClientSecret == "" {
			return nil
		}
		if pc.ClientID == "" || pc.ClientSecret == "" {
			return fmt.Errorf("%s_CLIENT_ID and %s_CLIENT_SECRET must both be set", env, env)
		}
		out = append(out, pc)
		return nil
	}
	tenant := os.Getenv("PULSEWARD_OAUTH_MICROSOFT_TENANT")
	if tenant == "" {
		tenant = "common"
	}
	builtin := []struct {
		pc  ProviderConfig
		env string
	}{
		{ProviderConfig{ID: "google", Label: "Google", Issuer: "https://accounts.google.com"}, "PULSEWARD_OAUTH_GOOGLE"},
		{microsoftConfig(tenant), "PULSEWARD_OAUTH_MICROSOFT"},
		{ProviderConfig{ID: "github", Label: "GitHub", AuthURL: github.Endpoint.AuthURL, TokenURL: github.Endpoint.TokenURL,
			APIBase: "https://api.github.com"}, "PULSEWARD_OAUTH_GITHUB"},
	}
	for _, b := range builtin {
		if err := add(b.pc, b.env); err != nil {
			return nil, err
		}
	}
	for _, id := range strings.Split(os.Getenv("PULSEWARD_OIDC_PROVIDERS"), ",") {
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		// passkey is a sign-in method of its own: organizations allow methods and providers in one list.
		if !providerIDRe.MatchString(id) || id == "google" || id == "microsoft" || id == "github" || id == "passkey" {
			return nil, fmt.Errorf("PULSEWARD_OIDC_PROVIDERS: invalid or reserved id %q (lowercase letters and digits)", id)
		}
		env := "PULSEWARD_OIDC_" + strings.ToUpper(id)
		pc := ProviderConfig{ID: id, Label: os.Getenv(env + "_LABEL"), Issuer: os.Getenv(env + "_ISSUER")}
		if pc.Label == "" {
			pc.Label = id
		}
		if pc.Issuer == "" || os.Getenv(env+"_CLIENT_ID") == "" {
			return nil, fmt.Errorf("%s_ISSUER and %s_CLIENT_ID are required", env, env)
		}
		if err := add(pc, env); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// microsoftConfig: the multi-tenant aliases discover a templated issuer, so the token's iss is checked
// against its own tid. A specific tenant (its tenant ID) gets the strict issuer check, so tokens
// from any other tenant are rejected.
func microsoftConfig(tenant string) ProviderConfig {
	pc := ProviderConfig{ID: "microsoft", Label: "Microsoft", Issuer: "https://login.microsoftonline.com/" + url.PathEscape(tenant) + "/v2.0"}
	switch tenant {
	case "common", "organizations", "consumers":
		pc.IssuerTemplate = "https://login.microsoftonline.com/{tid}/v2.0"
	}
	return pc
}

type provider struct {
	ProviderConfig
	redirectURL string

	mu      sync.Mutex
	discov  *oidc.Provider // discovered lazily, so an unreachable IdP never blocks startup
	httpCli *http.Client   // tests only
}

func newProvider(pc ProviderConfig, baseURL string) *provider {
	return &provider{ProviderConfig: pc, redirectURL: baseURL + "/api/v1/auth/oauth/" + pc.ID + "/callback"}
}

func (p *provider) ctx(ctx context.Context) context.Context {
	if p.httpCli != nil {
		ctx = oidc.ClientContext(ctx, p.httpCli)
	}
	return ctx
}

// config returns the OAuth2 config, discovering the OIDC endpoints on first use.
func (p *provider) config(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	c := &oauth2.Config{ClientID: p.ClientID, ClientSecret: p.ClientSecret, RedirectURL: p.redirectURL}
	if p.Issuer == "" {
		c.Endpoint = oauth2.Endpoint{AuthURL: p.AuthURL, TokenURL: p.TokenURL}
		c.Scopes = []string{"read:user", "user:email"}
		return c, nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discov == nil {
		dctx := p.ctx(ctx)
		if p.IssuerTemplate != "" {
			// Multi-tenant discovery reports a templated issuer; the real check happens per token.
			dctx = oidc.InsecureIssuerURLContext(dctx, p.Issuer)
		}
		d, err := oidc.NewProvider(dctx, p.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("oidc discovery %s: %w", p.ID, err)
		}
		p.discov = d
	}
	c.Endpoint = p.discov.Endpoint()
	c.Scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	v := p.discov.Verifier(&oidc.Config{ClientID: p.ClientID, SkipIssuerCheck: p.IssuerTemplate != ""})
	return c, v, nil
}

type externalIdentity struct {
	Subject, Email, Name, Avatar string
	EmailVerified                bool
}

func (p *provider) identity(ctx context.Context, cfg *oauth2.Config, v *oidc.IDTokenVerifier, tok *oauth2.Token, nonce string) (externalIdentity, error) {
	if v == nil {
		return p.githubIdentity(ctx, cfg, tok)
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := v.Verify(ctx, raw)
	if err != nil {
		return externalIdentity{}, err
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(nonce)) != 1 {
		return externalIdentity{}, errors.New("nonce mismatch")
	}
	var c struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"` // bool, or "true" at some providers
		XmsEdov       any    `json:"xms_edov"`       // Microsoft: email domain owner verified
		Name          string `json:"name"`
		Picture       string `json:"picture"`
		Tid           string `json:"tid"`
	}
	if err := idt.Claims(&c); err != nil {
		return externalIdentity{}, err
	}
	if p.IssuerTemplate != "" {
		if c.Tid == "" || idt.Issuer != strings.Replace(p.IssuerTemplate, "{tid}", c.Tid, 1) {
			return externalIdentity{}, errors.New("issuer does not match the token's tenant")
		}
	}
	isTrue := func(v any) bool { return v == true || v == "true" || v == "1" || v == float64(1) }
	return externalIdentity{Subject: idt.Subject, Email: c.Email, Name: c.Name, Avatar: c.Picture,
		EmailVerified: c.Email != "" && (isTrue(c.EmailVerified) || isTrue(c.XmsEdov))}, nil
}

func (p *provider) githubIdentity(ctx context.Context, cfg *oauth2.Config, tok *oauth2.Token) (externalIdentity, error) {
	cli := cfg.Client(p.ctx(ctx), tok)
	get := func(path string, v any) error {
		req, _ := http.NewRequestWithContext(ctx, "GET", p.APIBase+path, nil)
		req.Header.Set("Accept", "application/vnd.github+json")
		res, err := cli.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("github %s: %s", path, res.Status)
		}
		return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(v)
	}
	var u struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := get("/user", &u); err != nil {
		return externalIdentity{}, err
	}
	if u.ID == 0 {
		return externalIdentity{}, errors.New("github: user without id")
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := get("/user/emails", &emails); err != nil {
		return externalIdentity{}, err
	}
	id := externalIdentity{Subject: strconv.FormatInt(u.ID, 10), Name: u.Name, Avatar: u.AvatarURL}
	if id.Name == "" {
		id.Name = u.Login
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			id.Email, id.EmailVerified = e.Email, true
		}
	}
	return id, nil
}

func (m *Module) provider(id string) *provider {
	for _, p := range m.providers {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (m *Module) listProviders(w http.ResponseWriter, r *http.Request) error {
	type item struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	list := []item{}
	for _, p := range m.providers {
		list = append(list, item{p.ID, p.Label})
	}
	// passwordReset: "Forgot password?" works; emailVerification: verification links can be sent
	// (both: SMTP is configured). passkeyOrigin: the only origin passkeys work on, "" for none.
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"providers": list, "passwordReset": m.deps.Mail.Enabled(),
		"emailVerification": m.deps.Mail.Enabled(), "passkeyOrigin": m.passkeyOrigin})
	return nil
}

// safeRedirect allows only same-site relative paths; everything else becomes "/".
func safeRedirect(s string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.Contains(s, `\`) {
		return "/"
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f { // browsers drop tabs and newlines, turning "/\t/x" into "//x"
			return "/"
		}
	}
	return s
}

func withError(path, code string) string {
	u, err := url.Parse(path)
	if err != nil {
		return "/login?error=" + code
	}
	q := u.Query()
	q.Set("error", code)
	u.RawQuery = q.Encode()
	return u.String()
}

// oauthState travels in the pw_oauth cookie, sealed with a key derived from PULSEWARD_SECRET_KEY.
type oauthState struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Redirect string `json:"r"`
	LinkUser string `json:"l,omitempty"`
	Invite   string `json:"i,omitempty"`
	Exp      int64  `json:"e"`
}

const oauthTTL = 10 * time.Minute

func (m *Module) oauthStart(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := m.provider(r.PathValue("provider"))
	if p == nil {
		http.Redirect(w, r, "/login?error=unknown_provider", http.StatusFound)
		return nil
	}
	q := r.URL.Query()
	state, _ := newToken()
	nonce, _ := newToken()
	st := oauthState{Provider: p.ID, State: state, Verifier: oauth2.GenerateVerifier(), Nonce: nonce,
		Redirect: safeRedirect(q.Get("redirect")), Invite: truncate(q.Get("invite"), 256), Exp: time.Now().Add(oauthTTL).Unix()}
	if q.Get("link") == "1" {
		pr, err := m.authenticateSession(r)
		if err != nil {
			http.Redirect(w, r, "/login?redirect="+url.QueryEscape(st.Redirect), http.StatusFound)
			return nil
		}
		// A linked account is a lasting way in (it survives password changes): not from a stale session.
		if err := m.requireRecentAuth(ctx, pr.SessionID); err != nil {
			if errors.Is(err, errReauth) {
				http.Redirect(w, r, withError(st.Redirect, "reauth_required"), http.StatusFound)
				return nil
			}
			return err
		}
		st.LinkUser = pr.UserID
	}
	cfg, _, err := p.config(ctx)
	if err != nil {
		m.deps.Log.Error("oauth start", "provider", p.ID, "err", err)
		http.Redirect(w, r, "/login?error=oauth_failed", http.StatusFound)
		return nil
	}
	raw, _ := json.Marshal(st)
	m.setCookie(w, oauthCookie, base64.RawURLEncoding.EncodeToString(seal(m.stateKey, raw)), oauthTTL)
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(st.Verifier)}
	if p.Issuer != "" {
		opts = append(opts, oidc.Nonce(st.Nonce))
	}
	http.Redirect(w, r, cfg.AuthCodeURL(st.State, opts...), http.StatusFound)
	return nil
}

func (m *Module) readOAuthState(r *http.Request) (oauthState, error) {
	var st oauthState
	c, err := r.Cookie(oauthCookie)
	if err != nil {
		return st, errors.New("state cookie missing")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return st, err
	}
	raw, err := open(m.stateKey, sealed)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if st.Provider != r.PathValue("provider") || time.Now().Unix() > st.Exp ||
		subtle.ConstantTimeCompare([]byte(st.State), []byte(r.URL.Query().Get("state"))) != 1 {
		return st, errors.New("state mismatch")
	}
	return st, nil
}

// oauthCallback always answers with a redirect to the dashboard, also on internal errors.
func (m *Module) oauthCallback(w http.ResponseWriter, r *http.Request) error {
	if err := m.finishOAuth(w, r); err != nil {
		m.deps.Log.Error("oauth callback", "provider", r.PathValue("provider"), "err", err)
		http.Redirect(w, r, "/login?error=oauth_failed", http.StatusFound)
	}
	return nil
}

func (m *Module) finishOAuth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("provider")
	redirect := func(path string) error { http.Redirect(w, r, path, http.StatusFound); return nil }
	fail := func(code, step string, err error) error {
		m.deps.Log.Warn("sign-in failed", "method", "oauth", "provider", id, "step", step, "err", err)
		return redirect("/login?error=" + code)
	}
	m.clearCookie(w, oauthCookie)
	p := m.provider(id)
	if p == nil {
		return redirect("/login?error=unknown_provider")
	}
	st, err := m.readOAuthState(r)
	if err != nil {
		return fail("oauth_failed", "state", err)
	}
	if e := r.URL.Query().Get("error"); e != "" {
		return fail("oauth_failed", "provider", errors.New(truncate(e, 64)))
	}
	cfg, verifier, err := p.config(ctx)
	if err != nil {
		return fail("oauth_failed", "discovery", err)
	}
	tok, err := cfg.Exchange(p.ctx(ctx), r.URL.Query().Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return fail("oauth_failed", "exchange", err)
	}
	ident, err := p.identity(p.ctx(ctx), cfg, verifier, tok, st.Nonce)
	if err != nil {
		return fail("oauth_failed", "identity", err)
	}
	method := "oauth:" + p.ID

	var userID string
	var twoFactor bool
	err = m.deps.Pool.QueryRow(ctx, `SELECT u.id::text, `+twoFactorOn+`
		FROM auth.identities i JOIN auth.users u ON u.id = i.user_id WHERE i.provider = $1 AND i.subject = $2`, p.ID, ident.Subject).Scan(&userID, &twoFactor)
	known := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	switch {
	case st.LinkUser != "" && known:
		if userID != st.LinkUser {
			return redirect(withError(st.Redirect, "identity_in_use"))
		}
		return redirect(st.Redirect)

	case st.LinkUser != "":
		// The flow must end in the same signed-in session it started in.
		if pr, err := m.authenticateSession(r); err != nil || pr.UserID != st.LinkUser {
			return fail("oauth_failed", "link_session", err)
		}
		var identityID string
		err := m.deps.Pool.QueryRow(ctx, `INSERT INTO auth.identities (user_id, provider, subject, email) VALUES ($1, $2, $3, $4)
			RETURNING id::text`, st.LinkUser, p.ID, ident.Subject, ident.Email).Scan(&identityID)
		if isUniqueViolation(err) {
			return redirect(withError(st.Redirect, "identity_in_use"))
		}
		if err != nil {
			return err
		}
		m.audit(ctx, st.LinkUser, kernel.AuditEvent{Action: "auth.identity.linked", TargetType: "identity", TargetID: identityID,
			Meta: map[string]any{"provider": p.ID}})
		if err := m.verifyByProvider(ctx, st.LinkUser, method, ident); err != nil {
			return err
		}
		return redirect(st.Redirect)

	case known:
		if err := m.verifyByProvider(ctx, userID, method, ident); err != nil {
			return err
		}

	case !known:
		if !ident.EmailVerified {
			return fail("email_unverified", "email", errors.New("no verified email"))
		}
		var exists bool
		if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users WHERE lower(email) = lower($1))`,
			ident.Email).Scan(&exists); err != nil {
			return err
		}
		if exists { // never auto-link by email: the user signs in and links from the account page
			return redirect("/login?error=account_exists")
		}
		if empty, err := m.needsSetup(ctx); err != nil {
			return err
		} else if empty {
			return redirect("/login?error=signup_closed")
		}
		if err := m.signupAllowed(ctx, st.Invite, ident.Email); err != nil {
			var apiErr *kernel.APIError
			if !errors.As(err, &apiErr) {
				return err
			}
			return redirect("/login?error=signup_closed")
		}
		name := strings.TrimSpace(ident.Name)
		if name == "" {
			name, _, _ = strings.Cut(ident.Email, "@")
		}
		var avatar *string
		if strings.HasPrefix(ident.Avatar, "https://") {
			avatar = &ident.Avatar
		}
		err := m.deps.Pool.QueryRow(ctx, `WITH u AS (
				INSERT INTO auth.users (email, name, avatar_url, email_verified_at) VALUES ($1, $2, $3, now()) RETURNING id)
			INSERT INTO auth.identities (user_id, provider, subject, email) SELECT id, $4, $5, $1 FROM u
			RETURNING user_id::text`, ident.Email, truncate(name, 100), avatar, p.ID, ident.Subject).Scan(&userID)
		if isUniqueViolation(err) {
			return redirect("/login?error=account_exists")
		}
		if err != nil {
			return err
		}
		m.audit(ctx, userID, kernel.AuditEvent{Action: "auth.user.created", TargetType: "user", TargetID: userID,
			Meta: map[string]any{"method": method, "invited": st.Invite != ""}})
	}

	if twoFactor {
		if err := m.startPending(w, ctx, userID, method); err != nil {
			return err
		}
		return redirect("/login/2fa?redirect=" + url.QueryEscape(st.Redirect))
	}
	if err := m.startSession(w, r, userID, method, false); err != nil {
		if errors.Is(err, errDisabled) {
			return redirect("/login?error=account_disabled")
		}
		return err
	}
	return redirect(st.Redirect)
}
