// SPDX-License-Identifier: AGPL-3.0-only

package tenancy

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Accepting must not need a second connection inside its transaction: parallel accepts then used up
// the pool while each waited for one more, and the whole server hung.
func TestParallelAcceptsDoNotStarveThePool(t *testing.T) {
	e := setup(t)
	owner := e.user("")
	slug, _ := e.org(owner)
	email := uniq() + "@example.com"
	invitee := e.user(email)
	r := e.want(e.do("POST", "/api/v1/orgs/"+slug+"/invitations", owner, map[string]string{"email": email, "role": "member"}), 201)
	path := "/api/v1/invitations/" + r.body["token"].(string) + "/accept"
	done := make(chan int, 100)
	var wg sync.WaitGroup
	for range cap(done) {
		wg.Go(func() { done <- e.do("POST", path, invitee).code })
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("accepts hang")
	}
	close(done)
	ok := 0
	for c := range done {
		if c == http.StatusOK {
			ok++
		} else if c != http.StatusNotFound {
			t.Errorf("accept: %d", c)
		}
	}
	if ok != 1 {
		t.Errorf("%d accepts succeeded, want 1", ok)
	}
}

// A demoted admin must not keep power handed back by someone they gave it to.
func TestDemotionDropsGrantChain(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	admin, v1, v2, other := e.user(""), e.user(""), e.user(""), e.user("")
	e.addMember(orgID, admin, kernel.RoleAdmin)
	for _, u := range []string{v1, v2, other} {
		e.addMember(orgID, u, kernel.RoleViewer)
	}
	grant := func(from, to, perm string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `INSERT INTO tenancy.grants (org_id, user_id, permission, granted_by) VALUES ($1, $2, $3, $4)`, orgID, to, perm, from); err != nil {
			t.Fatal(err)
		}
	}
	const perm = "demo.settings.manage"
	grant(admin, v1, perm)
	grant(v1, v2, perm)
	grant(v2, admin, perm)
	grant(owner, other, perm) // not from the chain: stays
	e.want(e.do("PATCH", "/api/v1/orgs/"+slug+"/members/"+admin, owner, map[string]string{"role": "viewer"}), 200)
	org := kernel.Org{ID: orgID, Slug: slug}
	for u, want := range map[string]bool{admin: false, v1: false, v2: false, other: true} {
		if got, err := e.ten.Can(ctx, userP(u), perm, org, nil); err != nil || got != want {
			t.Errorf("can = %v %v, want %v", got, err, want)
		}
	}
}

// UserCan judges someone who is not signed in here: the org's session policies are not theirs to pass.
func TestUserCanIgnoresSessionPolicy(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := e.user("")
	slug, orgID := e.org(owner)
	if _, err := e.pool.Exec(ctx, `UPDATE tenancy.organizations SET require_two_factor = true, allowed_sign_in = '{google}' WHERE id = $1`, orgID); err != nil {
		t.Fatal(err)
	}
	org := kernel.Org{ID: orgID, Slug: slug}
	if ok, err := e.ten.UserCan(ctx, owner, "demo.settings.manage", org, nil); !ok || err != nil {
		t.Errorf("owner: %v %v", ok, err)
	}
	if ok, err := e.ten.UserCan(ctx, e.user(""), "demo.settings.manage", org, nil); ok || err != nil {
		t.Errorf("stranger: %v %v", ok, err)
	}
}
