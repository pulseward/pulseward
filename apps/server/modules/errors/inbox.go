// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"slices"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Personal notifications (kernel.UserNotifier): an issue assigned to someone (by someone else), a
// comment on an issue assigned to them, an @mention in a comment. Failures are logged: the change
// they report is already stored.

// assigneeOf returns the assignee of issue number n of p ("" for none), read before an update.
func (m *Module) assigneeOf(ctx context.Context, p kernel.Project, n int64) string {
	var a string
	_ = m.deps.Pool.QueryRow(ctx, `SELECT COALESCE(assignee_id::text, '') FROM errors.issues WHERE project_id = $1 AND number = $2`, p.ID, n).Scan(&a)
	return a
}

// notifyAssigned tells the issue's assignee when it changed from prev.
func (m *Module) notifyAssigned(ctx context.Context, p kernel.Project, iss Issue, prev string) {
	if iss.AssigneeID == nil || *iss.AssigneeID == prev {
		return
	}
	m.notifyUsers(ctx, []string{*iss.AssigneeID}, kernel.CategoryAssigned, kernel.Notification{Source: "errors", Event: "issue.assigned",
		Severity: kernel.SeverityInfo, Title: iss.ShortID + " was assigned to you", Body: iss.Title, URL: iss.URL, Project: &p, DedupKey: iss.ID})
}

// notifyBulkAssigned tells user once about a bulk call (PATCH /issues) that assigned issues to
// them, counted per project: "12 issues were assigned to you", linking to their assigned issues
// (any status, the project filter when only one project changed). The notice's project is the one
// with the most of them (the assignee was checked to see every project of the call).
func (m *Module) notifyBulkAssigned(ctx context.Context, user string, assigned map[kernel.Project]int64) {
	var total int64
	var top kernel.Project
	for p, n := range assigned {
		total += n
		if top.ID == "" || n > assigned[top] || n == assigned[top] && p.Slug < top.Slug {
			top = p
		}
	}
	if total == 0 {
		return
	}
	q := url.Values{"status": {"all"}, "q": {"assigned:me"}}
	if len(assigned) == 1 {
		q.Set("project", top.Slug)
	}
	title := fmt.Sprintf("%d issues were assigned to you", total)
	if total == 1 {
		title = "1 issue was assigned to you"
	}
	m.notifyUsers(ctx, []string{user}, kernel.CategoryAssigned, kernel.Notification{Source: "errors", Event: "issue.assigned",
		Severity: kernel.SeverityInfo, Title: title, Project: &top, DedupKey: "bulk:" + rand.Text(), // one notice per call
		URL: m.baseURL + "/" + kernel.OrgFrom(ctx).Slug + "/errors/issues?" + q.Encode()})
}

// notifyComment tells the members mentioned in a new comment, and the issue's assignee.
func (m *Module) notifyComment(ctx context.Context, issueID, body string) {
	if m.deps.UserNotify == nil {
		return
	}
	p, org := project(ctx), kernel.OrgFrom(ctx)
	var number int64
	var assignee string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT number, COALESCE(assignee_id::text, '') FROM errors.issues WHERE id = $1`, issueID).
		Scan(&number, &assignee); err != nil {
		m.deps.Log.Error("comment notification", "issue_id", issueID, "err", err)
		return
	}
	short := shortID(p.Slug, number)
	n := kernel.Notification{Source: "errors", Severity: kernel.SeverityInfo, Body: body, Project: &p, DedupKey: issueID,
		URL: m.baseURL + "/" + org.Slug + "/errors/issues/" + short}
	mentioned, err := m.deps.UserNotify.Mentioned(ctx, org, body)
	if err != nil {
		m.deps.Log.Error("comment mentions", "issue_id", issueID, "err", err)
	}
	if len(mentioned) > 0 {
		n.Event, n.Title = "issue.mention", "You were mentioned on "+short
		m.notifyUsers(ctx, mentioned, kernel.CategoryMentions, n)
	}
	if assignee != "" && !slices.Contains(mentioned, assignee) {
		n.Event, n.Title = "issue.comment", "New comment on "+short
		m.notifyUsers(ctx, []string{assignee}, kernel.CategoryComments, n)
	}
}

func (m *Module) notifyUsers(ctx context.Context, users []string, category string, n kernel.Notification) {
	if m.deps.UserNotify == nil {
		return
	}
	org := kernel.OrgFrom(ctx)
	if err := m.deps.UserNotify.NotifyUsers(ctx, &org, users, category, n); err != nil {
		m.deps.Log.Error("user notification", "event", n.Event, "err", err)
	}
}
