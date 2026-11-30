// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// inboxRec records personal notifications; Mentioned resolves "@<user ID>".
type inboxRec struct {
	mu    sync.Mutex
	calls []inboxCall
}

type inboxCall struct {
	users    []string
	category string
	n        kernel.Notification
}

func (r *inboxRec) NotifyUsers(_ context.Context, _ *kernel.Org, users []string, category string, n kernel.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, inboxCall{users, category, n})
	return nil
}

func (r *inboxRec) Mentioned(_ context.Context, _ kernel.Org, text string) ([]string, error) {
	var out []string
	for _, w := range strings.Fields(text) {
		if strings.HasPrefix(w, "@") {
			out = append(out, w[1:])
		}
	}
	return out, nil
}

func (r *inboxRec) take() []inboxCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.calls
	r.calls = nil
	return c
}

func TestInboxNotifications(t *testing.T) {
	e := newAPIEnv(t)
	rec := &inboxRec{}
	e.m.deps.UserNotify = rec
	o := e.org("web")
	member, other := e.member(o, kernel.RoleMember), e.member(o, kernel.RoleMember)
	e.event(e.issue(o.projects["web"], 1, apiIssue{"Boom", "c", "error", "unresolved"}), time.Now(), "", "", nil)
	b := o.base("web")

	// Assigning to someone notifies them once; the same assignee again or a status change does not.
	e.want("PATCH", b+"/issues/1", member, map[string]any{"assignee": other}, 200)
	e.want("PATCH", b+"/issues/1", member, map[string]any{"assignee": other}, 200)
	e.want("PATCH", b+"/issues/1", member, map[string]any{"status": "resolved"}, 200)
	c := rec.take()
	if len(c) != 1 || c[0].users[0] != other || c[0].category != kernel.CategoryAssigned || c[0].n.Event != "issue.assigned" ||
		c[0].n.Title != "WEB-1 was assigned to you" || c[0].n.Project == nil || c[0].n.Project.ID != o.projects["web"] || !strings.HasSuffix(c[0].n.URL, "/errors/issues/WEB-1") {
		t.Fatalf("assigned: %+v", c)
	}

	// A comment notifies the assignee; one mentioning them sends the mention only.
	e.want("POST", b+"/issues/1/comments", member, map[string]any{"body": "looking"}, 201)
	c = rec.take()
	if len(c) != 1 || c[0].category != kernel.CategoryComments || c[0].users[0] != other || c[0].n.Body != "looking" {
		t.Fatalf("comment: %+v", c)
	}
	e.want("POST", b+"/issues/1/comments", member, map[string]any{"body": "hey @" + other}, 201)
	c = rec.take()
	if len(c) != 1 || c[0].category != kernel.CategoryMentions || c[0].users[0] != other || c[0].n.Title != "You were mentioned on WEB-1" {
		t.Fatalf("mention: %+v", c)
	}
}
