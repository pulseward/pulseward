// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"slices"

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
		Title: inc.ShortID + " on " + inc.MonitorName + " was assigned to you", Body: inc.Cause, Project: &p, DedupKey: inc.ID,
		URL: m.baseURL + "/" + org.Slug + "/uptime/incidents/" + inc.ShortID + "?project=" + inc.Project}
	if err := m.deps.UserNotify.NotifyUsers(ctx, &org, []string{to}, kernel.CategoryAssigned, n); err != nil {
		m.deps.Log.Error("user notification", "event", n.Event, "err", err)
	}
}

// notifyComment tells the members mentioned in a new comment on inc, and inc's assignee.
func (m *Module) notifyComment(ctx context.Context, inc incidentJSON, body string) {
	if m.deps.UserNotify == nil {
		return
	}
	org := kernel.OrgFrom(ctx)
	p := kernel.Project{ID: inc.projectID, OrgID: org.ID, Slug: inc.Project}
	n := kernel.Notification{Source: "uptime", Severity: kernel.SeverityInfo, Body: body, Project: &p, DedupKey: inc.ID,
		URL: m.baseURL + "/" + org.Slug + "/uptime/incidents/" + inc.ShortID + "?project=" + inc.Project}
	mentioned, err := m.deps.UserNotify.Mentioned(ctx, org, body)
	if err != nil {
		m.deps.Log.Error("comment mentions", "incident_id", inc.ID, "err", err)
	}
	notify := func(users []string, category string) {
		if err := m.deps.UserNotify.NotifyUsers(ctx, &org, users, category, n); err != nil {
			m.deps.Log.Error("user notification", "event", n.Event, "err", err)
		}
	}
	if len(mentioned) > 0 {
		n.Event, n.Title = "incident.mention", "You were mentioned on "+inc.ShortID+" ("+inc.MonitorName+")"
		notify(mentioned, kernel.CategoryMentions)
	}
	if inc.AssigneeID != nil && !slices.Contains(mentioned, *inc.AssigneeID) {
		n.Event, n.Title = "incident.comment", "New comment on "+inc.ShortID+" ("+inc.MonitorName+")"
		notify([]string{*inc.AssigneeID}, kernel.CategoryComments)
	}
}
