// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Deleting an account leaves every organization like leaving does, or none while it is the only
// owner of one.
func TestRemoveUser(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	owner, admin, viewer := e.user(""), e.user(""), e.user("")
	slug, orgID := e.org(owner)
	soleSlug, soleID := e.org(admin)
	e.addMember(orgID, admin, kernel.RoleAdmin)
	e.addMember(orgID, viewer, kernel.RoleViewer)
	base := "/api/v1/orgs/" + slug
	e.want(e.do("POST", base+"/grants", admin, map[string]string{"userId": viewer, "permission": "tenancy.members.manage"}), 201)
	e.want(e.do("POST", base+"/invitations", admin, map[string]string{"email": "new-" + uniq() + "@example.com", "role": "viewer"}), 201)
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := e.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	remove := func() error {
		var audit func()
		err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) (err error) {
			audit, err = e.ten.RemoveUser(ctx, tx, admin, "admin@example.com")
			return err
		})
		if err == nil {
			audit()
		}
		return err
	}

	var refused *kernel.APIError
	if err := remove(); !errors.As(err, &refused) || refused.Code != "last_owner" || !strings.Contains(refused.Message, "Org "+soleSlug) || strings.Contains(refused.Message, "Org "+slug) {
		t.Fatalf("only owner: %v", err)
	}
	if n := count(`SELECT count(*) FROM tenancy.memberships WHERE user_id = $1`, admin); n != 2 {
		t.Fatalf("the refusal removed memberships: %d left", n)
	}

	e.addMember(soleID, owner, kernel.RoleOwner)
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT (SELECT count(*) FROM tenancy.memberships WHERE user_id = $1) + (SELECT count(*) FROM tenancy.grants WHERE granted_by = $1)
		+ (SELECT count(*) FROM tenancy.invitations WHERE invited_by = $1)`, admin); n != 0 {
		t.Errorf("%d memberships, issued grants or invitations left", n)
	}
	if n := count(`SELECT count(*) FROM tenancy.memberships WHERE org_id = $1`, orgID); n != 2 {
		t.Errorf("other members: %d", n)
	}
	if ev := e.aud.find("tenancy.member.removed", admin); ev == nil {
		t.Error("not audited")
	}
}
