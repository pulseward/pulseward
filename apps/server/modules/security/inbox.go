// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"slices"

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
		Title: f.ShortID + " was assigned to you", Body: f.Title + ". Severity " + f.Severity + ", " + f.Status + ".", Project: &p, DedupKey: f.ID,
		URL: config.BaseURL() + "/" + org.Slug + "/security/findings/" + f.ShortID + "?project=" + f.Project}
	if err := m.deps.UserNotify.NotifyUsers(ctx, &org, []string{*to}, kernel.CategoryAssigned, n); err != nil {
		m.deps.Log.Error("user notification", "event", n.Event, "err", err)
	}
}

// notifyBulkAssigned sends one notice for the findings a bulk update newly assigned (not one per
// finding, which would fill the assignee's hourly cap), linking to their findings assigned to them.
func (m *Module) notifyBulkAssigned(ctx context.Context, list []findingJSON, in findingUpdate) {
	if len(list) <= 1 {
		for _, f := range list {
			m.notifyAssigned(ctx, f, in.Assignee)
		}
		return
	}
	if m.deps.UserNotify == nil {
		return
	}
	org := kernel.OrgFrom(ctx)
	f := list[0]
	// The assignee sees every project (checkUpdate), so the first one carries the notice.
	p := kernel.Project{ID: f.ProjectID, OrgID: org.ID, Slug: f.Project}
	q := url.Values{"assignee": {"me"}, "status": {"all"}}
	if in.Status != nil {
		q.Set("status", *in.Status)
	}
	if !slices.ContainsFunc(list, func(o findingJSON) bool { return o.ProjectID != f.ProjectID }) {
		q.Set("project", f.Project)
	}
	n := kernel.Notification{Source: "security", Event: "finding.assigned", Severity: kernel.SeverityInfo,
		Title: fmt.Sprintf("%d findings were assigned to you", len(list)), Body: "Assigned in one bulk action.",
		Project: &p, DedupKey: "bulk:" + rand.Text(), URL: config.BaseURL() + "/" + org.Slug + "/security/findings?" + q.Encode()}
	if err := m.deps.UserNotify.NotifyUsers(ctx, &org, []string{*in.Assignee}, kernel.CategoryAssigned, n); err != nil {
		m.deps.Log.Error("user notification", "event", n.Event, "err", err)
	}
}

// notifyComment tells the members mentioned in a new comment on f, and f's assignee.
func (m *Module) notifyComment(ctx context.Context, f findingJSON, body string) {
	if m.deps.UserNotify == nil {
		return
	}
	org := kernel.OrgFrom(ctx)
	p := kernel.Project{ID: f.ProjectID, OrgID: org.ID, Slug: f.Project}
	n := kernel.Notification{Source: "security", Severity: kernel.SeverityInfo, Body: body, Project: &p, DedupKey: f.ID,
		URL: config.BaseURL() + "/" + org.Slug + "/security/findings/" + f.ShortID + "?project=" + f.Project}
	mentioned, err := m.deps.UserNotify.Mentioned(ctx, org, body)
	if err != nil {
		m.deps.Log.Error("comment mentions", "finding_id", f.ID, "err", err)
	}
	notify := func(users []string, category string) {
		if err := m.deps.UserNotify.NotifyUsers(ctx, &org, users, category, n); err != nil {
			m.deps.Log.Error("user notification", "event", n.Event, "err", err)
		}
	}
	if len(mentioned) > 0 {
		n.Event, n.Title = "finding.mention", "You were mentioned on "+f.ShortID+": "+f.Title
		notify(mentioned, kernel.CategoryMentions)
	}
	if f.AssigneeID != nil && !slices.Contains(mentioned, *f.AssigneeID) {
		n.Event, n.Title = "finding.comment", "New comment on "+f.ShortID+": "+f.Title
		notify([]string{*f.AssigneeID}, kernel.CategoryComments)
	}
}
