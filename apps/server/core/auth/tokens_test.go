// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestAPITokens(t *testing.T) {
	e := newEnv(t, nil, nil)
	reg := kernel.NewRegistry()
	_ = reg.Add("uptime", []kernel.Permission{
		{Key: "uptime.monitors.view", Label: "View", Scope: kernel.ScopeProject, MinRole: kernel.RoleViewer},
		{Key: "uptime.monitors.manage", Label: "Manage", Scope: kernel.ScopeProject, MinRole: kernel.RoleAdmin},
	})
	e.mod.SetCatalog(reg, nil)
	c := e.setupAdmin()

	// Validation.
	c.must(422, `"scopes"`, "POST", "/api/v1/account/tokens", map[string]any{"name": "ci"})
	c.must(422, "matches no permission", "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"errors.*"}})
	c.must(422, "not a valid scope", "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"uptime.**"}})
	c.must(422, `"expiresInDays"`, "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"*"}, "expiresInDays": -1})
	c.must(422, `"org"`, "POST", "/api/v1/account/tokens", map[string]any{"name": "ci", "scopes": []string{"*"}, "org": "acme"})

	out := c.must(201, `"secret":"pwt_`, "POST", "/api/v1/account/tokens", map[string]any{"name": "ai", "scopes": []string{"uptime.*"}, "expiresInDays": 30})
	secret := out["secret"].(string)
	id := out["token"].(map[string]any)["id"].(string)
	c.must(200, `"name":"ai"`, "GET", "/api/v1/account/tokens", nil)
	c.must(200, `"uptime.monitors.manage"`, "GET", "/api/v1/account/tokens/scopes", nil)
	if !e.audit.has("auth.token.created") {
		t.Error("token creation not audited")
	}

	authn := func(raw string) (kernel.Principal, error) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+raw)
		return e.mod.Authenticate(r)
	}
	p, err := authn(secret)
	if err != nil || p.TokenID != id || p.UserID == "" || len(p.Scopes) != 1 || p.Scopes[0] != "uptime.*" || p.Method != "password" || p.InstanceAdmin {
		t.Fatalf("Authenticate = %+v, %v", p, err)
	}
	if _, err := authn("pwt_wrong"); err != kernel.ErrUnauthenticated {
		t.Errorf("unknown token: %v", err)
	}

	// A token cannot manage tokens or the account (User routes are session-only).
	tc := e.client()
	tc.xrw = false
	req := func(method, path string) int {
		r := httptest.NewRequest(method, e.srv.URL+path, nil)
		r.RequestURI = ""
		r.Header.Set("Authorization", "Bearer "+secret)
		res, err := tc.http.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if s := req("POST", "/api/v1/account/tokens"); s != 403 {
		t.Errorf("token creating a token: %d", s)
	}
	if s := req("GET", "/api/v1/account"); s != 403 {
		t.Errorf("token reading the account: %d", s)
	}

	// Expired and revoked tokens stop working.
	if _, err := e.pool.Exec(context.Background(), `UPDATE auth.api_tokens SET expires_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := authn(secret); err != kernel.ErrUnauthenticated {
		t.Errorf("expired token: %v", err)
	}
	c.must(200, `"tokens":[]`, "GET", "/api/v1/account/tokens", nil)
	if _, err := e.pool.Exec(context.Background(), `UPDATE auth.api_tokens SET expires_at = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	c.must(204, "", "DELETE", "/api/v1/account/tokens/"+id, nil)
	c.must(404, "not_found", "DELETE", "/api/v1/account/tokens/"+id, nil)
	if _, err := authn(secret); err != kernel.ErrUnauthenticated {
		t.Errorf("revoked token: %v", err)
	}

	// The token counts as 2FA only if its creating session had 2FA (this one had not).
	out = c.must(201, "pwt_", "POST", "/api/v1/account/tokens", map[string]any{"name": "ai3", "scopes": []string{"*"}})
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO auth.totp (user_id, secret, enabled_at) SELECT id, '\x00', now() FROM auth.users`); err != nil {
		t.Fatal(err)
	}
	if p, err := authn(out["secret"].(string)); err != nil || p.TwoFactor {
		t.Errorf("token from a session without 2FA: %+v, %v", p, err)
	}
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM auth.totp`); err != nil {
		t.Fatal(err)
	}

	// The account's own pages never accept the token: no session info, no OAuth identity linking.
	if s := req("GET", "/api/v1/auth/session"); s != 200 {
		t.Errorf("session info: %d", s)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+out["secret"].(string))
	if _, err := e.mod.authenticateSession(r); err != kernel.ErrUnauthenticated {
		t.Errorf("authenticateSession accepted a token: %v", err)
	}

	// A password change revokes every token.
	c.must(200, "", "POST", "/api/v1/account/password", map[string]string{"currentPassword": pw, "newPassword": pw + "!"})
	if _, err := authn(out["secret"].(string)); err != kernel.ErrUnauthenticated {
		t.Errorf("token after a password change: %v", err)
	}

	// Disabled users' tokens stop working.
	out = c.must(201, "pwt_", "POST", "/api/v1/account/tokens", map[string]any{"name": "ai2", "scopes": []string{"*"}})
	if _, err := e.pool.Exec(context.Background(), `UPDATE auth.users SET disabled_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := authn(out["secret"].(string)); err != kernel.ErrUnauthenticated {
		t.Errorf("disabled user's token: %v", err)
	}
}

// Tokens naming security.settings.manage or tenancy.projects.manage get the permissions split off
// them (migration 0009, idempotent).
func TestSplitScopesMigration(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.setupAdmin()
	ctx := context.Background()
	var id string
	if err := e.pool.QueryRow(ctx, `INSERT INTO auth.api_tokens (user_id, name, prefix, token_hash, scopes)
		SELECT id, 't', 'pwt_x', '\x01', ARRAY['security.settings.manage', 'tenancy.projects.manage', 'uptime.*'] FROM auth.users LIMIT 1
		RETURNING id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sql, err := os.ReadFile("migrations/0009_split_scopes.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := e.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	var scopes []string
	e.pool.QueryRow(ctx, `SELECT scopes FROM auth.api_tokens WHERE id = $1`, id).Scan(&scopes)
	if strings.Join(scopes, ",") != "security.settings.manage,tenancy.projects.manage,uptime.*,security.alerts.manage,tenancy.projects.delete" {
		t.Errorf("scopes: %v", scopes)
	}
}
