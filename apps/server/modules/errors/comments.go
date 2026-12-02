// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"net/http"

	"github.com/pulseward/pulseward/apps/server/internal/comments"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Comments on issues (internal/comments): read with errors.overview.view, written with
// errors.issues.manage, someone else's deleted with errors.settings.manage (audited
// errors.comment.deleted). Moved with the issue on merge.

type Comment = comments.Comment

const maxCommentRunes = comments.MaxRunes

func (m *Module) registerComments(r *kernel.Router) {
	h := &comments.Handlers{Pool: m.deps.Pool, Auditor: m.deps.Audit, Table: "errors.issue_comments", Parent: "issue_id",
		View: "errors.overview.view", Moderate: "errors.settings.manage", Audit: "errors.comment.deleted",
		Resolve: func(r *http.Request) (kernel.Project, string, error) {
			id, err := m.issueID(r)
			return project(r.Context()), id, err
		},
		Core:  func() (kernel.Directory, kernel.Tenancy) { return m.dir, m.tenancy },
		Added: func(ctx context.Context, _ kernel.Project, issueID, body string) { m.notifyComment(ctx, issueID, body) },
	}
	r.OrgWide("GET", "/issues/{issue}/comments", "errors.overview.view", inIssue(h.List))
	r.OrgWide("POST", "/issues/{issue}/comments", "errors.issues.manage", inIssue(h.Add))
	r.OrgWide("PATCH", "/issues/{issue}/comments/{comment}", "errors.issues.manage", inIssue(h.Edit))
	r.OrgWide("DELETE", "/issues/{issue}/comments/{comment}", "errors.issues.manage", inIssue(h.Delete))
}
