// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type inboxRec struct {
	users []string
	notes []kernel.Notification
}

func (r *inboxRec) NotifyUsers(_ context.Context, _ *kernel.Org, users []string, category string, n kernel.Notification) error {
	if category == kernel.CategoryAssigned {
		r.users, r.notes = append(r.users, users...), append(r.notes, n)
	}
	return nil
}
func (*inboxRec) Mentioned(context.Context, kernel.Org, string) ([]string, error) { return nil, nil }

func TestFindingAssignedNotification(t *testing.T) {
	e := newEnv(t)
	rec := &inboxRec{}
	e.mod.deps.UserNotify = rec
	p := e.project("", "")
	member := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role)
		SELECT id, $2, 'member' FROM tenancy.organizations WHERE slug = $1`, p.org, member); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		e.send(p, failedLogin("198.51.100.4", "x@y"))
	}
	f := e.findings(p, "")
	if len(f) == 0 {
		t.Fatal("no findings")
	}
	h := map[string]string{"X-Test-User": p.owner}
	for range 2 { // the second time nothing changes
		if code, _, body := e.do("PATCH", p.api("/findings/"+f[0].ID), h, map[string]any{"assignee": member}); code != 200 {
			t.Fatalf("assign: %d %s", code, body)
		}
	}
	e.do("PATCH", p.api("/findings/"+f[0].ID), h, map[string]any{"status": "acknowledged"})
	if len(rec.notes) != 1 || rec.users[0] != member || rec.notes[0].Event != "finding.assigned" || rec.notes[0].Project == nil || rec.notes[0].Project.ID == "" || rec.notes[0].Project.Slug != f[0].Project {
		t.Fatalf("notifications: %v %+v", rec.users, rec.notes)
	}
}

func TestBulkAssignedNotification(t *testing.T) {
	e := newEnv(t)
	rec := &inboxRec{}
	e.mod.deps.UserNotify = rec
	p := e.project("", "")
	member := e.user()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO tenancy.memberships (org_id, user_id, role)
		SELECT id, $2, 'member' FROM tenancy.organizations WHERE slug = $1`, p.org, member); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"198.51.100.4", "198.51.100.5", "198.51.100.6"} {
		for range 10 {
			e.send(p, failedLogin(ip, ip+"@y"))
		}
	}
	f := e.findings(p, "")
	if len(f) < 3 {
		t.Fatalf("findings: %d", len(f))
	}
	ids := []string{}
	for _, x := range f {
		ids = append(ids, x.ID)
	}
	h := map[string]string{"X-Test-User": p.owner}
	for range 2 { // the second time nobody is newly assigned
		if code, _, body := e.do("PATCH", p.api("/findings"), h, map[string]any{"ids": ids, "assignee": member}); code != 200 {
			t.Fatalf("assign: %d %s", code, body)
		}
	}
	if len(rec.notes) != 1 || rec.users[0] != member {
		t.Fatalf("notifications: %v %+v", rec.users, rec.notes)
	}
	n := rec.notes[0]
	if n.Title != fmt.Sprintf("%d findings were assigned to you", len(f)) || !strings.Contains(n.URL, "assignee=me") ||
		!strings.Contains(n.URL, "project="+f[0].Project) || !strings.HasPrefix(n.DedupKey, "bulk:") || n.Project == nil {
		t.Fatalf("notification: %+v", n)
	}
}
