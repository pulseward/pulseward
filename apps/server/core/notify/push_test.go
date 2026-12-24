// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type fakePush struct {
	mu   sync.Mutex
	sent []string // user IDs
	last kernel.Notification
	fail map[string]error
}

func (f *fakePush) PushAlert(_ context.Context, user string, _ kernel.Org, n kernel.Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail[user]; err != nil {
		return err
	}
	f.sent, f.last = append(f.sent, user), n
	return nil
}

func TestPushChannel(t *testing.T) {
	e := setup(t)
	fp := &fakePush{fail: map[string]error{}}
	e.m.SetPush(fp)
	e.m.SetCore(nil, e.ten, nil)
	o := e.org()
	alice, viewer, stranger := e.member(o, kernel.RoleMember), e.member(o, kernel.RoleViewer), e.user()
	b := base(o) + "/channels"
	body := func(ids ...string) map[string]any {
		return map[string]any{"name": "Phones", "type": "push", "members": ids}
	}

	// Only members of this organization.
	for _, bad := range []map[string]any{body(), body(stranger), body(o.owner, e.org().owner), {"name": "x", "type": "push"}} {
		if r := string(e.want("POST", b, o.owner, bad, 422)); !strings.Contains(r, `"members"`) {
			t.Errorf("%v: %s", bad, r)
		}
	}
	e.want("POST", b, o.owner, map[string]any{"name": "x", "type": "push", "members": []string{alice}, "url": "https://x.example"}, 422)
	ch := e.create(o, body(o.owner, alice, alice))
	if !slices.Equal(ch.Members, []string{o.owner, alice}) {
		t.Fatalf("created %+v", ch)
	}
	if strings.Contains(string(e.want("GET", b, viewer, nil, 200)), alice) {
		t.Error("viewer list names the members")
	}

	if r := string(e.want("POST", b+"/"+ch.ID+"/test", o.owner, nil, 200)); !strings.Contains(r, `"ok":true`) || len(fp.sent) != 2 {
		t.Fatalf("test: %s, sent %v", r, fp.sent)
	}

	// One member fails for now: the retry goes to them alone.
	ctx := context.Background()
	fp.sent, fp.fail[alice] = nil, errors.New("the push service answered HTTP 503")
	_ = e.m.Notify(ctx, o.Org, []string{ch.ID}, sample.Notification)
	_ = e.m.deliverDue(ctx)
	if status, lastErr, _, _ := e.state(ch.ID); status != "pending" || lastErr != "1 of 2 recipients failed: the push service answered HTTP 503" {
		t.Errorf("partial: %s %q", status, lastErr)
	}
	delete(fp.fail, alice)
	e.due()
	_ = e.m.deliverDue(ctx)
	if status, _, _, _ := e.state(ch.ID); status != "sent" || !slices.Equal(fp.sent, []string{o.owner, alice}) {
		t.Errorf("retry: %s, sent %v", status, fp.sent)
	}
	if !strings.HasSuffix(fp.last.Title, sample.Title) || fp.last.Title == sample.Title {
		t.Errorf("title %q lacks the severity and project", fp.last.Title)
	}

	// Someone who left stays saved without blocking an update; a new stranger does not get in.
	if _, err := e.pool.Exec(ctx, `DELETE FROM tenancy.memberships WHERE user_id = $1`, alice); err != nil {
		t.Fatal(err)
	}
	e.want("PUT", b+"/"+ch.ID, o.owner, body(o.owner, alice), 200)
	e.want("PUT", b+"/"+ch.ID, o.owner, map[string]any{"name": "Renamed", "type": "push"}, 200)
	e.want("PUT", b+"/"+ch.ID, o.owner, body(o.owner, stranger), 422)
	e.want("PUT", b+"/"+ch.ID, o.owner, map[string]any{"name": "Hook", "type": "webhook"}, 422) // needs a URL
}
