// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// notifyAssigned puts "finding assigned to you" into the new assignee's inbox (kernel.UserNotifier;
// the acting user is skipped there). f is the finding before the change.
func (m *Module) notifyAssigned(ctx context.Context, f findingJSON, to *string) {
	if m.deps.UserNotify == nil || to == nil || *to == "" || (f.AssigneeID != nil && *f.AssigneeID == *to) {
		return
	}
	org := kernel.OrgFrom(ctx)
	p := kernel.Project{ID: f.ProjectID, OrgID: org.ID, Slug: f.Project}
	n := kernel.Notification{Source: "security", Event: "finding.assigned", Severity: kernel.SeverityInfo,
		Title: "Finding " + f.Title + " was assigned to you", Body: "Severity " + f.Severity + ", " + f.Status + ".", Project: &p, DedupKey: f.ID,
		URL: config.BaseURL() + "/" + org.Slug + "/security/findings/" + f.ID + "?project=" + f.Project}
	if err := m.deps.UserNotify.NotifyUsers(ctx, &org, []string{*to}, kernel.CategoryAssigned, n); err != nil {
		m.deps.Log.Error("user notification", "event", n.Event, "err", err)
	}
}
