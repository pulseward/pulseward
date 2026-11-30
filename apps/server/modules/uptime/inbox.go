// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// notifyAssigned puts "incident assigned to you" into the new assignee's inbox (kernel.UserNotifier;
// the acting user is skipped there). inc is the incident before the change.
func (m *Module) notifyAssigned(ctx context.Context, inc incidentJSON, to string) {
	if m.deps.UserNotify == nil || to == "" || (inc.AssigneeID != nil && *inc.AssigneeID == to) {
		return
	}
	org := kernel.OrgFrom(ctx)
	p := kernel.Project{ID: inc.projectID, OrgID: org.ID, Slug: inc.Project}
	n := kernel.Notification{Source: "uptime", Event: "incident.assigned", Severity: kernel.SeverityInfo,
		Title: "Incident on " + inc.MonitorName + " was assigned to you", Body: inc.Cause, Project: &p, DedupKey: inc.ID,
		URL: m.baseURL + "/" + org.Slug + "/uptime/incidents/" + inc.ID + "?project=" + inc.Project}
	if err := m.deps.UserNotify.NotifyUsers(ctx, &org, []string{to}, kernel.CategoryAssigned, n); err != nil {
		m.deps.Log.Error("user notification", "event", n.Event, "err", err)
	}
}
