// SPDX-License-Identifier: AGPL-3.0-only

// Package auth is the core authentication module: users, sessions, passwords, OAuth/OIDC sign-in,
// two-factor authentication. It implements kernel.Authenticator and kernel.Directory.
package auth

import (
	"context"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	sessionCookie   = "pw_session"
	twoFactorCookie = "pw_2fa"
	oauthCookie     = "pw_oauth"
	passkeyCookie   = "pw_passkey"

	sessionIdle     = 7 * 24 * time.Hour
	sessionAbsolute = 30 * 24 * time.Hour
	pendingTTL      = 10 * time.Minute
	resetTTL        = time.Hour
)

// Config is read from the environment by LoadConfig (see .env.example).
type Config struct {
	SecretKey  []byte // PULSEWARD_SECRET_KEY, 32 bytes base64
	BaseURL    string // PULSEWARD_BASE_URL, e.g. https://pulseward.example.com
	OpenSignup bool   // PULSEWARD_OPEN_SIGNUP=true lets anyone register
	Providers  []ProviderConfig
}

func LoadConfig() (Config, error) {
	c := Config{
		BaseURL:    config.BaseURL(),
		OpenSignup: os.Getenv("PULSEWARD_OPEN_SIGNUP") == "true",
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	if err != nil || len(key) != 32 {
		return c, errors.New("PULSEWARD_SECRET_KEY must be 32 bytes, base64 encoded (openssl rand -base64 32)")
	}
	c.SecretKey = key
	if c.BaseURL == "" {
		c.BaseURL = "http://localhost:8080"
	}
	c.Providers, err = providersFromEnv()
	return c, err
}

type Module struct {
	deps      kernel.Deps
	tenancy   kernel.Tenancy
	cfg       Config
	secure    bool // cookies get Secure when BaseURL is https
	totpKey   []byte
	codeKey   []byte // recovery code HMAC
	failKey   []byte // auth.login_failures key HMAC
	stateKey  []byte
	emailKey  []byte            // email change links (profile.go)
	byIP      *ratelimit.Window // rate limits per client IP
	byAccount *ratelimit.Window // rate limits per email or user
	providers []*provider
	perms     *kernel.Registry // token scopes (SetCatalog)
	mail      mailAdmin        // SMTP status and test email (SetMail); nil in tests
	modules   []kernel.Module
	// resetSlots bounds the reset emails prepared in the background (forgotPassword).
	resetSlots chan struct{}
	name       instanceName // settings.go
	// webauthn and the one origin passkeys work on (what browsers report as location.origin): nil and
	// "" when the base URL cannot do WebAuthn (passkeys.go).
	webauthn      *webauthn.WebAuthn
	passkeyOrigin string
}

func New(deps kernel.Deps, tenancy kernel.Tenancy, cfg Config) *Module {
	m := &Module{
		deps:       deps,
		tenancy:    tenancy,
		cfg:        cfg,
		secure:     strings.HasPrefix(cfg.BaseURL, "https://"),
		totpKey:    deriveKey(cfg.SecretKey, "totp"),
		codeKey:    deriveKey(cfg.SecretKey, "recovery-codes"),
		failKey:    deriveKey(cfg.SecretKey, "login-failures"),
		stateKey:   deriveKey(cfg.SecretKey, "oauth-state"),
		emailKey:   deriveKey(cfg.SecretKey, "email-change"),
		byIP:       ratelimit.NewWindow(),
		byAccount:  ratelimit.NewWindow(),
		resetSlots: make(chan struct{}, 4),
	}
	m.webauthn, m.passkeyOrigin = newWebAuthn(cfg.BaseURL)
	for _, pc := range cfg.Providers {
		m.providers = append(m.providers, newProvider(pc, cfg.BaseURL))
	}
	if u, err := url.Parse(cfg.BaseURL); !m.secure && err == nil && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		deps.Log.Warn("PULSEWARD_BASE_URL is not https: session cookies are sent without Secure", "base_url", cfg.BaseURL)
	}
	return m
}

func (m *Module) Info() kernel.Info {
	return kernel.Info{ID: "auth", Label: "Authentication", Core: true}
}
func (m *Module) Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations")
	return sub
}
func (m *Module) Permissions() []kernel.Permission { return nil }

func (m *Module) Register(r *kernel.Router) error {
	r.Public("GET", "/auth/session", m.getSession)
	r.Public("GET", "/auth/providers", m.listProviders)
	r.Public("POST", "/auth/setup", m.setup)
	r.Public("POST", "/auth/setup/options", m.signupOptions(purposeSetup))
	r.Public("POST", "/auth/register", m.register)
	r.Public("POST", "/auth/register/options", m.signupOptions(purposeRegister))
	r.Public("POST", "/auth/login", m.login)
	r.Public("GET", "/auth/login/2fa", m.secondFactors)
	r.Public("POST", "/auth/login/2fa/options", m.login2FAOptions)
	r.Public("POST", "/auth/login/2fa", m.login2FA)
	r.Public("POST", "/auth/passkey/options", m.passkeyLoginOptions)
	r.Public("POST", "/auth/passkey", m.passkeyLogin)
	r.Public("POST", "/auth/logout", m.logout)
	r.Public("POST", "/auth/reset-password", m.resetPassword)
	r.Public("POST", "/auth/forgot-password", m.forgotPassword)
	r.Public("POST", "/auth/verify-email", m.verifyEmail)
	r.Public("GET", "/auth/oauth/{provider}/start", m.oauthStart)
	r.Public("GET", "/auth/oauth/{provider}/callback", m.oauthCallback)

	r.User("GET", "/account", m.getAccount)
	// The providers of the configured geolocation data ({sources: [{name, url}]}, empty without a
	// database), so the dashboard can credit them where it shows geo data. ?ip= adds `location`
	// (country, region, city, ASN of a public IP; empty fields otherwise) for the IP page.
	r.User("GET", "/geoip", geoip)
	r.User("PATCH", "/account", m.patchAccount)
	r.User("DELETE", "/account", m.deleteAccount)
	r.User("POST", "/account/email", m.changeEmail)
	r.User("POST", "/account/password", m.changePassword)
	r.User("POST", "/account/reauth/options", m.reauthOptions)
	r.User("POST", "/account/reauth", m.reauth)
	r.User("POST", "/account/verify-email", m.resendVerification)
	r.User("POST", "/account/2fa/setup", m.setup2FA)
	r.User("POST", "/account/2fa/enable", m.enable2FA)
	r.User("POST", "/account/2fa/disable", m.disable2FA)
	r.User("POST", "/account/2fa/recovery-codes", m.regenerateRecoveryCodes)
	r.User("GET", "/account/identities", m.listIdentities)
	r.User("DELETE", "/account/identities/{id}", m.deleteIdentity)
	r.User("GET", "/account/passkeys", m.listPasskeys)
	r.User("POST", "/account/passkeys/options", m.addPasskeyOptions)
	r.User("POST", "/account/passkeys", m.addPasskey)
	r.User("DELETE", "/account/passkeys/{id}", m.deletePasskey)
	// Personal API tokens: managed in a session only, so a token can never mint another token.
	r.User("GET", "/account/tokens", m.listTokens)
	r.User("POST", "/account/tokens", m.createToken)
	r.User("DELETE", "/account/tokens/{id}", m.revokeToken)
	r.User("GET", "/account/tokens/scopes", m.tokenScopes)
	r.User("GET", "/account/sessions", m.listSessions)
	r.User("DELETE", "/account/sessions", m.deleteOtherSessions)
	r.User("DELETE", "/account/sessions/{id}", m.deleteSession)
	r.User("POST", "/auth/admin/users/{id}/reset-link", m.adminResetLink)
	r.User("GET", "/auth/admin/users", m.adminListUsers)
	r.User("POST", "/auth/admin/users/{id}/disable", m.adminDisableUser)
	r.User("POST", "/auth/admin/users/{id}/enable", m.adminEnableUser)
	r.User("POST", "/auth/admin/users/{id}/admin", m.adminSetAdmin)
	r.User("GET", "/auth/admin/settings", m.adminSettings)
	r.User("PUT", "/auth/admin/settings", m.adminSaveSettings)
	r.User("GET", "/auth/admin/mail", m.adminMail)
	r.User("PUT", "/auth/admin/mail", m.adminMailSave)
	r.User("GET", "/auth/admin/geoip", m.adminGeoIP)
	r.User("POST", "/auth/admin/geoip/check", m.adminGeoIPCheck)
	r.User("POST", "/auth/admin/mail/test", m.adminMailTest)
	return nil
}

func geoip(w http.ResponseWriter, r *http.Request) error {
	sources := clientinfo.Attribution()
	if sources == nil {
		sources = []clientinfo.Source{}
	}
	out := struct {
		Sources  []clientinfo.Source `json:"sources"`
		Location *clientinfo.Info    `json:"location,omitempty"`
	}{Sources: sources}
	if v := r.URL.Query().Get("ip"); v != "" {
		ip, err := netip.ParseAddr(v)
		if err != nil {
			return kernel.Invalid(map[string]string{"ip": "must be an IP address"})
		}
		loc := clientinfo.Lookup(ip, "")
		out.Location = &loc
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// Authenticate implements kernel.Authenticator: a personal API token when the request carries
// "Authorization: Bearer" (cookies are then ignored), else a valid, unrevoked pw_session cookie
// within the idle (7 days, rolling) and absolute (30 days) lifetime.
func (m *Module) Authenticate(r *http.Request) (kernel.Principal, error) {
	if raw := kernel.BearerKey(r); raw != "" {
		return m.authenticateToken(r.Context(), raw)
	}
	return m.authenticateSession(r)
}

// authenticateSession is Authenticate without API tokens: for the public auth handlers that act on
// the account itself (session info, OAuth identity linking), which a token must never reach.
func (m *Module) authenticateSession(r *http.Request) (kernel.Principal, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	ctx := r.Context()
	var p kernel.Principal
	var lastSeen time.Time
	// TwoFactor: this session passed 2FA, and 2FA is still on.
	err = m.deps.Pool.QueryRow(ctx, `SELECT s.id::text, u.id::text, u.instance_admin, s.last_seen_at, s.method,
			s.two_factor AND `+twoFactorOn+`
		FROM auth.sessions s JOIN auth.users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND u.disabled_at IS NULL AND s.expires_at > now() AND s.last_seen_at > now() - make_interval(secs => $2)`,
		hashToken(c.Value), sessionIdle.Seconds()).Scan(&p.SessionID, &p.UserID, &p.InstanceAdmin, &lastSeen, &p.Method, &p.TwoFactor)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	if err != nil {
		return kernel.Principal{}, fmt.Errorf("authenticate: %w", err)
	}
	p.Kind = kernel.PrincipalUser
	if time.Since(lastSeen) > time.Minute {
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE auth.sessions SET last_seen_at = now() WHERE id = $1 AND last_seen_at < now() - interval '1 minute'`, p.SessionID); err != nil {
			return kernel.Principal{}, fmt.Errorf("touch session: %w", err)
		}
	}
	return p, nil
}

// SessionPrincipals returns the principals of those of the given sessions that are still signed in
// (the conditions of authenticateSession), for core/notifications: a push device lives as long as its session.
func (m *Module) SessionPrincipals(ctx context.Context, ids []string) (map[string]kernel.Principal, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT s.id::text, u.id::text, u.instance_admin, s.method,
			s.two_factor AND `+twoFactorOn+`
		FROM auth.sessions s JOIN auth.users u ON u.id = s.user_id
		WHERE s.id = ANY($1::uuid[]) AND s.revoked_at IS NULL AND u.disabled_at IS NULL AND s.expires_at > now() AND s.last_seen_at > now() - make_interval(secs => $2)`,
		ids, sessionIdle.Seconds())
	out := map[string]kernel.Principal{}
	p := kernel.Principal{Kind: kernel.PrincipalUser}
	_, err := pgx.ForEachRow(rows, []any{&p.SessionID, &p.UserID, &p.InstanceAdmin, &p.Method, &p.TwoFactor}, func() error {
		out[p.SessionID] = p
		return nil
	})
	return out, err
}

// Users implements kernel.Directory.
func (m *Module) Users(ctx context.Context, ids []string) (map[string]kernel.UserInfo, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT u.id::text, u.email, u.name, coalesce(u.avatar_url, ''), `+twoFactorOn+`
		FROM auth.users u WHERE u.id = ANY(SELECT x::uuid FROM unnest($1::text[]) x WHERE pg_input_is_valid(x, 'uuid'))`, ids)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[kernel.UserInfo])
	if err != nil {
		return nil, err
	}
	out := make(map[string]kernel.UserInfo, len(list))
	for _, u := range list {
		out[u.ID] = u
	}
	return out, nil
}

// user is the account object of the API (GET /api/v1/account, GET /api/v1/auth/session).
type user struct {
	ID            string  `json:"id"`
	Email         string  `json:"email"`
	Name          string  `json:"name"`
	AvatarURL     *string `json:"avatarUrl"`
	InstanceAdmin bool    `json:"instanceAdmin"`
	TwoFactor     bool    `json:"twoFactorEnabled"`
	HasPassword   bool    `json:"hasPassword"`
	// EmailVerified: the user proved access to the address (verify.go). Accepting invitations needs
	// it while email is configured.
	EmailVerified bool `json:"emailVerified"`
	// The factors behind TwoFactor: an authenticator app, at least one passkey.
	TOTPEnabled bool `json:"totpEnabled"`
	HasPasskey  bool `json:"hasPasskey"`
}

// SQL conditions on auth.users u. An account has two-factor authentication while it has an
// authenticator app or a passkey; ask twoFactorOn, never one of the tables alone.
const (
	totpOn      = `EXISTS (SELECT 1 FROM auth.totp t WHERE t.user_id = u.id AND t.enabled_at IS NOT NULL)`
	hasPasskey  = `EXISTS (SELECT 1 FROM auth.passkeys k WHERE k.user_id = u.id)`
	twoFactorOn = `(` + totpOn + ` OR ` + hasPasskey + `)`
)

// userCols is scanned by position into user and adminUser (admin.go).
const userCols = `u.id::text, u.email, u.name, u.avatar_url, u.instance_admin, ` + twoFactorOn + `, u.password_hash IS NOT NULL,
	u.email_verified_at IS NOT NULL, ` + totpOn + `, ` + hasPasskey

func (m *Module) userByID(ctx context.Context, id string) (user, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+userCols+` FROM auth.users u WHERE u.id = $1`, id)
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[user])
}

// startSession creates a session for userID, sets the cookie and records the sign-in. twoFactor:
// the sign-in passed the second factor. A session the browser still had is revoked, not left behind.
func (m *Module) startSession(w http.ResponseWriter, r *http.Request, userID, method string, twoFactor bool) error {
	ctx := r.Context()
	meta := kernel.MetaFrom(ctx)
	// The one gate for every sign-in path (password, OAuth, after 2FA): disabled users get no session.
	var disabled bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM auth.users WHERE id = $1`, userID).Scan(&disabled); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if disabled {
		m.deps.Log.Warn("sign-in failed", "method", method, "reason", "disabled", "user_id", userID)
		m.auditFailed(ctx, userID, method, "disabled")
		return errDisabled
	}
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE auth.sessions SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`,
			hashToken(c.Value)); err != nil {
			return fmt.Errorf("create session: %w", err)
		}
	}
	// Ended sessions are kept for a month (support, forensics), then their IP and user agent go too.
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.sessions WHERE LEAST(expires_at, revoked_at) < now() - interval '30 days'`); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	tok, hash := newToken()
	var sid string
	err := m.deps.Pool.QueryRow(ctx, `INSERT INTO auth.sessions (user_id, token_hash, expires_at, ip, user_agent, method, two_factor)
		VALUES ($1, $2, now() + make_interval(secs => $3), $4, $5, $6, $7) RETURNING id::text`,
		userID, hash, sessionAbsolute.Seconds(), meta.IP, truncate(meta.UserAgent, 512), method, twoFactor).Scan(&sid)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	m.setCookie(w, sessionCookie, tok, sessionAbsolute)
	m.audit(ctx, userID, kernel.AuditEvent{Action: "auth.user.signed_in", TargetType: "user", TargetID: userID,
		Meta: map[string]any{"method": method, "session_id": sid}})
	return nil
}

// audit records e with userID as the actor; public routes have no principal in ctx yet.
func (m *Module) audit(ctx context.Context, userID string, e kernel.AuditEvent) {
	if _, ok := kernel.PrincipalFrom(ctx); !ok {
		ctx = kernel.WithPrincipal(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: userID})
	}
	m.deps.Audit.Record(ctx, e)
}

// auditFailed records a failed sign-in into an existing account. The actor is unknown (system):
// whoever tried is not necessarily the account owner. Rate limits bound the volume.
func (m *Module) auditFailed(ctx context.Context, userID, method, reason string) {
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "auth.user.sign_in_failed", TargetType: "user", TargetID: userID,
		Meta: map[string]any{"method": method, "reason": reason}})
}

func (m *Module) setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(maxAge.Seconds()),
		HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteLaxMode})
}

func (m *Module) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteLaxMode})
}

func truncate(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}
