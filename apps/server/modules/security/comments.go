// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"net/http"

	"github.com/pulseward/pulseward/apps/server/internal/comments"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Comments on findings (internal/comments), on the finding's raising project:
//
//	GET    /findings/{id}/comments                   security.overview.view
//	POST   /findings/{id}/comments {body}            security.findings.manage
//	POST   /findings/{id}/assessment {body}          security.findings.comment: adds a comment too, for an
//	                                                 agent's token that must not change the finding
//	PATCH  /findings/{id}/comments/{comment} {body}  security.findings.manage, own only
//	DELETE /findings/{id}/comments/{comment}         own, or with security.settings.manage (audited security.comment.deleted)
func (m *Module) registerComments(r *kernel.Router) {
	h := &comments.Handlers{Pool: m.deps.Pool, Auditor: m.deps.Audit, Table: "security.finding_comments", Parent: "finding_id",
		View: "security.overview.view", Moderate: "security.settings.manage", Audit: "security.comment.deleted",
		Resolve: func(r *http.Request) (kernel.Project, string, error) {
			f, err := m.finding(r.Context(), r.PathValue("id"))
			return projectOf(r.Context(), f.ProjectID), f.ID, err
		},
		Core: func() (kernel.Directory, kernel.Tenancy) { return m.dir, m.tenancy },
		Added: func(ctx context.Context, _ kernel.Project, id, body string) {
			if f, err := m.finding(ctx, id); err == nil {
				m.notifyComment(ctx, f, body)
			}
		},
	}
	const view, write = "security.overview.view", "security.findings.manage"
	r.OrgWide("GET", "/findings/{id}/comments", view, h.List)
	r.OrgWide("POST", "/findings/{id}/comments", write, h.Add)
	r.OrgWide("POST", "/findings/{id}/assessment", "security.findings.comment", h.Add)
	r.OrgWide("PATCH", "/findings/{id}/comments/{comment}", write, h.Edit)
	r.OrgWide("DELETE", "/findings/{id}/comments/{comment}", write, h.Delete)
}

// projectOf returns the request's project with that ID.
func projectOf(ctx context.Context, id string) kernel.Project {
	for _, p := range kernel.ProjectsFrom(ctx) {
		if p.ID == id {
			return p
		}
	}
	return kernel.Project{ID: id, OrgID: kernel.OrgFrom(ctx).ID}
}
