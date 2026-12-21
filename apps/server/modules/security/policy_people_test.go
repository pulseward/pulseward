// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"testing"
)

// An org's sign-in and 2FA policies apply to who makes a request (testAuth's sessions pass them), not
// to who is shown in it: comments and assignees keep working.
func TestPeopleUnderSignInPolicy(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	var evs []map[string]any
	for range 20 {
		evs = append(evs, failedLogin("203.0.113.180", "a@x"))
	}
	e.send(p, evs...)
	f := e.findings(p, "rule=brute_force_ip")[0]
	if _, err := e.pool.Exec(context.Background(), `UPDATE tenancy.organizations SET allowed_sign_in = '{google}', require_two_factor = true WHERE slug = $1`, p.org); err != nil {
		t.Fatal(err)
	}
	hdr := map[string]string{"X-Test-User": p.owner}
	if code, _, b := e.do("PATCH", p.api("/findings/"+f.ID), hdr, map[string]string{"assignee": "me"}); code != 200 {
		t.Fatalf("assign: %d %s", code, b)
	}
	if got := e.findings(p, "rule=brute_force_ip")[0].Assignee; got == nil || got.Former {
		t.Errorf("assignee: %+v", got)
	}
	e.post(p.api("/findings/"+f.ID+"/comments"), p.owner, map[string]string{"body": "seen"})
	type list struct {
		Comments []struct {
			Author struct {
				Former bool `json:"former"`
			} `json:"author"`
		} `json:"comments"`
	}
	if c := get[list](e, p.api("/findings/"+f.ID+"/comments"), p.owner).Comments; len(c) != 1 || c[0].Author.Former {
		t.Errorf("comments: %+v", c)
	}
}
