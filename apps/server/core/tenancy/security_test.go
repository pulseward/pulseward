// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// tokenDo sends a request as user through an API token with scopes ("<scope>,<scope>|<org ID>").
func (e *env) tokenDo(method, path, user, token string, body any) resp {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("X-Test-User", user)
	req.Header.Set("X-Test-Token", token)
	req.Header.Set("Authorization", "Bearer pwt_test")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := resp{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

// A token scoped to member management cannot hand out (or act on) roles beyond its scopes.
func TestTokenCannotEscalateRoles(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	member := e.user("")
	e.addMember(orgID, member, kernel.RoleMember)
	base := "/api/v1/orgs/" + slug
	narrow := "tenancy.members.manage,tenancy.members.view|"

	e.want(e.tokenDo("POST", base+"/invitations", owner, narrow, map[string]string{"email": "x@example.com", "role": "owner"}), 403)
	e.want(e.tokenDo("PATCH", base+"/members/"+member, owner, narrow, map[string]string{"role": "owner"}), 403)
	e.want(e.tokenDo("PATCH", base+"/members/"+member, owner, narrow, map[string]string{"role": "admin"}), 403)
	e.want(e.tokenDo("DELETE", base+"/members/"+member, owner, narrow, nil), 403)
	// A full-scope token acts like its user.
	e.want(e.tokenDo("PATCH", base+"/members/"+member, owner, "*|", map[string]string{"role": "admin"}), 200)
}

// The security policy belongs to owners; admins keep the rest of the org settings.
func TestSecurityPolicyOwnersOnly(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin := e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	base := "/api/v1/orgs/" + slug

	e.want(e.do("PATCH", base, admin+"#password", map[string]any{"name": "Renamed"}), 200)
	for _, body := range []map[string]any{{"requireTwoFactor": false}, {"allowedSignIn": []string{}}, {"allowedEmailDomains": []string{}}} {
		e.want(e.do("PATCH", base, admin+"#password", body), 403)
	}
	e.want(e.do("PATCH", base, owner+"#password", map[string]any{"allowedEmailDomains": []string{"example.com"}}), 200)
}

// Members who do not meet the org's session policy can still leave it.
func TestLeaveDespitePolicy(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	member := e.user("")
	e.addMember(orgID, member, kernel.RoleMember)
	base := "/api/v1/orgs/" + slug
	e.want(e.do("PATCH", base, owner+"+2fa", map[string]any{"requireTwoFactor": true}), 200)
	e.want(e.do("GET", base, member), 403)
	e.want(e.do("DELETE", base+"/membership", member), 204)
	e.want(e.do("DELETE", base+"/membership", member), 404)
	e.want(e.do("DELETE", "/api/v1/orgs/nope-"+uniq()+"/membership", member), 404)
}

// Grants a member issued go when their role no longer holds the permission (demotion, removal),
// so two admins cannot keep admin power through grants to each other.
func TestDemotionDropsIssuedGrants(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	a, b := e.user(""), e.user("")
	e.addMember(orgID, a, kernel.RoleAdmin)
	e.addMember(orgID, b, kernel.RoleAdmin)
	base := "/api/v1/orgs/" + slug
	e.want(e.do("POST", base+"/grants", a, map[string]string{"userId": b, "permission": "tenancy.members.manage"}), 201)
	e.want(e.do("POST", base+"/grants", b, map[string]string{"userId": a, "permission": "tenancy.members.manage"}), 201)

	e.want(e.do("PATCH", base+"/members/"+a, owner, map[string]string{"role": "viewer"}), 200)
	e.want(e.do("PATCH", base+"/members/"+b, owner, map[string]string{"role": "viewer"}), 200)
	var n int
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM tenancy.grants WHERE org_id = $1`, orgID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d grants survived the demotion", n)
	}
	if ev := e.aud.find("tenancy.grant.removed", a); ev == nil || ev.Meta["reason"] != "granter_demoted" {
		t.Errorf("audit: %+v", ev)
	}
}

// Invitations above the caller's role can neither be revoked nor replaced; replacing is audited.
func TestInvitationRankRules(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin := e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	base := "/api/v1/orgs/" + slug

	r := e.want(e.do("POST", base+"/invitations", owner, map[string]string{"email": "cto@example.com", "role": "owner"}), 201)
	ownerInv := r.body["invitation"].(map[string]any)["id"].(string)
	e.want(e.do("DELETE", base+"/invitations/"+ownerInv, admin), 403)
	e.want(e.do("POST", base+"/invitations", admin, map[string]string{"email": "cto@example.com", "role": "member"}), 403)

	r = e.want(e.do("POST", base+"/invitations", admin, map[string]string{"email": "dev@example.com", "role": "member"}), 201)
	first := r.body["invitation"].(map[string]any)["id"].(string)
	e.want(e.do("POST", base+"/invitations", admin, map[string]string{"email": "dev@example.com", "role": "admin"}), 201)
	if ev := e.aud.find("tenancy.invitation.revoked", first); ev == nil || ev.Meta["reason"] != "replaced" {
		t.Errorf("replaced invitation not audited: %+v", ev)
	}
	e.want(e.do("DELETE", base+"/invitations/"+ownerInv, owner), 204)
}
