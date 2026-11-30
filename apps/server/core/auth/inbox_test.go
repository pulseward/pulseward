// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type inboxRec struct {
	orgs  []*kernel.Org
	cats  []string
	notes []kernel.Notification
}

func (r *inboxRec) NotifyUsers(_ context.Context, org *kernel.Org, _ []string, category string, n kernel.Notification) error {
	r.orgs, r.cats, r.notes = append(r.orgs, org), append(r.cats, category), append(r.notes, n)
	return nil
}
func (*inboxRec) Mentioned(context.Context, kernel.Org, string) ([]string, error) { return nil, nil }

// TestSecurityNotification: account security changes reach the in-app inbox, also without SMTP.
func TestSecurityNotification(t *testing.T) {
	e := newEnv(t, nil, nil)
	rec := &inboxRec{}
	e.mod.deps.UserNotify = rec
	admin := e.setupAdmin()
	admin.must(200, `"ok"`, "POST", "/api/v1/account/password", map[string]string{"currentPassword": pw, "newPassword": "another long password"})
	if len(rec.notes) != 1 || rec.orgs[0] != nil || rec.cats[0] != kernel.CategoryAccount || rec.notes[0].Title != "Your Pulseward password was changed" {
		t.Fatalf("notifications: %+v %v", rec.notes, rec.cats)
	}
}
