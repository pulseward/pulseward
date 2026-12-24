// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

const (
	tokenPrefix    = "pwt_"
	maxTokens      = 50 // active tokens per user
	maxScopes      = 50
	maxTokenDays   = 3650
	tokenTouchLag  = time.Minute // last_used_at is written at most this often per token
	tokenPrefixLen = len(tokenPrefix) + 6
)

// SetCatalog hands over the permission registry and the modules, for validating token scopes and
// listing them in the token form. Called once at startup, after Platform.Add.
func (m *Module) SetCatalog(perms *kernel.Registry, mods []kernel.Module) {
	m.perms, m.modules = perms, mods
}

var scopeRe = regexp.MustCompile(`^(\*|[a-z_]+)(\.(\*|[a-z_]+))*$`)

// scopeError validates one scope pattern: well-formed and covering at least one permission.
func (m *Module) scopeError(s string) string {
	if !scopeRe.MatchString(s) {
		return fmt.Sprintf("%q is not a valid scope (e.g. *, uptime.*, *.*.view, uptime.monitors.manage)", s)
	}
	for _, p := range m.perms.All() {
		if kernel.ScopeMatch(s, p.Key) {
			return ""
		}
	}
	return fmt.Sprintf("%q matches no permission", s)
}

type tokenJSON struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	OrgID      *string    `json:"orgId"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

const tokenCols = `id::text, name, prefix, scopes, org_id::text, expires_at, created_at, last_used_at`

// listTokens returns the user's active (unrevoked, unexpired) tokens.
func (m *Module) listTokens(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+tokenCols+` FROM auth.api_tokens
		WHERE user_id = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())
		ORDER BY created_at DESC`, principal(r).UserID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tokenJSON])
	if err != nil {
		return fmt.Errorf("list tokens: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"tokens": list})
	return nil
}

func (m *Module) createToken(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		Org           string   `json:"org"` // slug; "" = every org of the user
		ExpiresInDays int      `json:"expiresInDays"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	p := principal(r)
	fields := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	validName(fields, in.Name)
	switch {
	case len(in.Scopes) == 0:
		fields["scopes"] = "Choose at least one scope."
	case len(in.Scopes) > maxScopes:
		fields["scopes"] = fmt.Sprintf("At most %d scopes.", maxScopes)
	default:
		for _, s := range in.Scopes {
			if e := m.scopeError(s); e != "" {
				fields["scopes"] = e
				break
			}
		}
	}
	if in.ExpiresInDays < 0 || in.ExpiresInDays > maxTokenDays {
		fields["expiresInDays"] = fmt.Sprintf("must be between 0 (never) and %d days", maxTokenDays)
	}
	var orgID *string
	if in.Org != "" {
		org, err := m.tenancy.Org(ctx, in.Org)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return err
		}
		member := false
		if err == nil {
			// Policy errors (2FA, sign-in method) mean the session cannot use the org: no token for it.
			member, err = m.tenancy.Can(ctx, p, "tenancy.org.view", org, nil)
			if err != nil && !errors.Is(err, kernel.ErrTwoFactorRequired) && !errors.Is(err, kernel.ErrSignInMethod) {
				return err
			}
		}
		if !member {
			fields["org"] = "You are not a member of this organization, or it requires another sign-in."
		}
		orgID = &org.ID
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	// A token outlives the session (signing out does not revoke it): a stolen session alone must
	// not be enough to mint one.
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	tok, _ := newToken()
	raw := tokenPrefix + tok
	var expires *time.Time
	if in.ExpiresInDays > 0 {
		t := time.Now().Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)
		expires = &t
	}
	var t tokenJSON
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// The user row lock serialises concurrent creates, so the cap holds.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE`, p.UserID); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth.api_tokens WHERE user_id = $1 AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > now())`, p.UserID).Scan(&active); err != nil {
			return fmt.Errorf("count tokens: %w", err)
		}
		if active >= maxTokens {
			return kernel.Errorf(http.StatusConflict, "too_many_tokens", "You have %d active tokens. Revoke one first.", maxTokens)
		}
		rows, _ := tx.Query(ctx, `INSERT INTO auth.api_tokens (user_id, name, prefix, token_hash, scopes, org_id, method, two_factor, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+tokenCols,
			p.UserID, in.Name, raw[:tokenPrefixLen], hashToken(raw), in.Scopes, orgID, p.Method, p.TwoFactor, expires)
		var err error
		t, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[tokenJSON])
		return err
	})
	if err != nil {
		return fmt.Errorf("create token: %w", err)
	}
	meta := map[string]any{"name": t.Name, "prefix": t.Prefix, "scopes": t.Scopes, "expiresInDays": in.ExpiresInDays}
	if orgID != nil {
		meta["oneOrg"] = true // not which: every org of the user shows this event
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.token.created", TargetType: "token", TargetID: t.ID, Meta: meta})
	m.securityMail(ctx, p.UserID, "A new Pulseward API token was created", "A new API token named \""+oneLine(t.Name)+"\" (prefix "+t.Prefix+") was created")
	// The raw token is returned this once and never stored.
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"token": t, "secret": raw})
	return nil
}

func (m *Module) revokeToken(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principal(r)
	id := r.PathValue("id")
	var prefix string
	err := m.deps.Pool.QueryRow(ctx, `UPDATE auth.api_tokens SET revoked_at = now()
		WHERE id::text = $1 AND user_id = $2 AND revoked_at IS NULL RETURNING prefix`, id, p.UserID).Scan(&prefix)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.token.revoked", TargetType: "token", TargetID: id, Meta: map[string]any{"prefix": prefix}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// tokenScopes lists what a scope can name: every permission with its module, for the token form.
func (m *Module) tokenScopes(w http.ResponseWriter, _ *http.Request) error {
	type perm struct {
		Key    string `json:"key"`
		Label  string `json:"label"`
		Module string `json:"module"`
	}
	type module struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	perms, mods := []perm{}, []module{}
	for _, p := range m.perms.All() {
		perms = append(perms, perm{p.Key, p.Label, strings.SplitN(p.Key, ".", 2)[0]})
	}
	for _, mod := range m.modules {
		if i := mod.Info(); len(mod.Permissions()) > 0 {
			mods = append(mods, module{i.ID, i.Label})
		}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"permissions": perms, "modules": mods})
	return nil
}

// authenticateToken resolves "Authorization: Bearer pwt_..." to the token's user, narrowed by its
// scopes and org. Disabled users, revoked and expired tokens are unauthenticated.
func (m *Module) authenticateToken(ctx context.Context, raw string) (kernel.Principal, error) {
	if !strings.HasPrefix(raw, tokenPrefix) || len(raw) > 100 {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	p := kernel.Principal{Kind: kernel.PrincipalUser}
	var (
		org      *string
		lastUsed *time.Time
	)
	err := m.deps.Pool.QueryRow(ctx, `SELECT t.id::text, u.id::text, t.scopes, t.org_id::text, t.method, t.last_used_at,
			t.two_factor AND EXISTS (SELECT 1 FROM auth.totp x WHERE x.user_id = u.id AND x.enabled_at IS NOT NULL)
		FROM auth.api_tokens t JOIN auth.users u ON u.id = t.user_id
		WHERE t.token_hash = $1 AND t.revoked_at IS NULL AND u.disabled_at IS NULL
		  AND (t.expires_at IS NULL OR t.expires_at > now())`, hashToken(raw)).
		Scan(&p.TokenID, &p.UserID, &p.Scopes, &org, &p.Method, &lastUsed, &p.TwoFactor)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Principal{}, kernel.ErrUnauthenticated
	}
	if err != nil {
		return kernel.Principal{}, fmt.Errorf("authenticate token: %w", err)
	}
	if org != nil {
		p.TokenOrg = *org
	}
	if lastUsed == nil || time.Since(*lastUsed) > tokenTouchLag {
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE auth.api_tokens SET last_used_at = now() WHERE id = (SELECT id FROM auth.api_tokens
			WHERE id = $1 AND last_used_at IS NOT DISTINCT FROM $2 FOR UPDATE SKIP LOCKED)`, p.TokenID, lastUsed); err != nil {
			m.deps.Log.Error("api token last_used_at", "token", p.TokenID, "err", err) // bookkeeping only
		}
	}
	return p, nil
}
