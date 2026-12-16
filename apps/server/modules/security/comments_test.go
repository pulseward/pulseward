// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/internal/comments"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

type commentRec struct{ events []string }

func (r *commentRec) NotifyUsers(_ context.Context, _ *kernel.Org, users []string, _ string, n kernel.Notification) error {
	for _, u := range users {
		r.events = append(r.events, n.Event+":"+u)
	}
	return nil
}
func (*commentRec) Mentioned(context.Context, kernel.Org, string) ([]string, error) { return nil, nil }

func TestFindingComments(t *testing.T) {
	e := newEnv(t)
	rec := &commentRec{}
	e.mod.deps.UserNotify = rec
	p, other := e.project("", ""), e.project("", "")
	join := func(role string) string {
		u := e.user()
		if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role)
			SELECT id, $2, $3 FROM tenancy.organizations WHERE slug = $1`, p.org, u, role); err != nil {
			t.Fatal(err)
		}
		return u
	}
	viewer, member := join("viewer"), join("member")
	for range 10 {
		e.send(p, failedLogin("198.51.100.4", "x@y"))
	}
	f := e.findings(p, "")[0]
	as := func(u string) map[string]string { return map[string]string{"X-Test-User": u} }
	e.do("PATCH", p.api("/findings/"+f.ID), as(p.owner), map[string]any{"assignee": p.owner})
	b := p.api("/findings/" + f.ID + "/comments")

	if code, _, _ := e.do("POST", b, as(viewer), map[string]string{"body": "hi"}); code != 404 {
		t.Fatalf("viewer wrote: %d", code)
	}
	if code, _, _ := e.do("GET", other.api("/findings/"+f.ID+"/comments"), as(other.owner), nil); code != 404 {
		t.Fatalf("other org read: %d", code)
	}
	// The short ID addresses it like the UUID (case-insensitive), never in another org.
	if f.ShortID != strings.ToUpper(p.slug)+"-SEC-1" {
		t.Fatalf("short ID: %q", f.ShortID)
	}
	if got := get[struct{ Finding findingJSON }](e, p.api("/findings/"+strings.ToLower(f.ShortID)), p.owner).Finding; got.ID != f.ID {
		t.Fatalf("by short ID: %+v", got)
	}
	if code, _, _ := e.do("GET", other.api("/findings/"+f.ShortID), as(other.owner), nil); code != 404 {
		t.Fatalf("other org by short ID: %d", code)
	}
	var r struct{ Comment comments.Comment }
	code, _, body := e.do("POST", b, as(member), map[string]string{"body": "**Blocked** at the proxy.\n\n- checked logs"})
	if code != 201 || json.Unmarshal(body, &r) != nil || r.Comment.Author == nil || r.Comment.Author.ID != member {
		t.Fatalf("add: %d %s", code, body)
	}
	if rec.events[len(rec.events)-1] != "finding.comment:"+p.owner {
		t.Fatalf("notifications %v", rec.events)
	}
	var list struct{ Comments []comments.Comment }
	_, _, body = e.do("GET", b, as(viewer), nil)
	if json.Unmarshal(body, &list) != nil || len(list.Comments) != 1 || list.Comments[0].Body != "**Blocked** at the proxy.\n\n- checked logs" {
		t.Fatalf("list %s", body)
	}
	if code, _, _ := e.do("DELETE", b+"/"+r.Comment.ID, as(p.owner), nil); code != 204 {
		t.Fatalf("moderate: %d", code)
	}
	if a := e.audit.events[len(e.audit.events)-1]; a.Action != "security.comment.deleted" || a.TargetID != r.Comment.ID {
		t.Fatalf("audit %+v", a)
	}
}
