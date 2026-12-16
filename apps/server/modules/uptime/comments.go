// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"net/http"

	"github.com/pulseward/pulseward/apps/server/internal/comments"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Comments on incidents (internal/comments):
//
//	GET    /incidents/{id}/comments                   uptime.monitors.view
//	POST   /incidents/{id}/comments {body}            uptime.incidents.manage
//	PATCH  /incidents/{id}/comments/{comment} {body}  uptime.incidents.manage, own only
//	DELETE /incidents/{id}/comments/{comment}         own, or with uptime.settings.manage (audited uptime.comment.deleted)
func (m *Module) registerComments(r *kernel.Router) {
	h := &comments.Handlers{Pool: m.deps.Pool, Auditor: m.deps.Audit, Table: "uptime.incident_comments", Parent: "incident_id",
		View: "uptime.monitors.view", Moderate: "uptime.settings.manage", Audit: "uptime.comment.deleted",
		Resolve: func(r *http.Request) (kernel.Project, string, error) {
			inc, err := m.incident(r.Context(), r.PathValue("id"))
			return projectOf(r.Context(), inc.projectID), inc.ID, err
		},
		Core: func() (kernel.Directory, kernel.Tenancy) { return m.dir, m.tenancy },
		Added: func(ctx context.Context, _ kernel.Project, id, body string) {
			if inc, err := m.incident(ctx, id); err == nil {
				m.notifyComment(ctx, inc, body)
			}
		},
	}
	const view, write = "uptime.monitors.view", "uptime.incidents.manage"
	r.OrgWide("GET", "/incidents/{id}/comments", view, h.List)
	r.OrgWide("POST", "/incidents/{id}/comments", write, h.Add)
	r.OrgWide("PATCH", "/incidents/{id}/comments/{comment}", write, h.Edit)
	r.OrgWide("DELETE", "/incidents/{id}/comments/{comment}", write, h.Delete)
}

var errIncidentNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Incident not found.")

// shortTag marks an incident's short ID (kernel.ShortID): WEB-INC-7.
const shortTag = "INC"

// incident returns incident id (UUID or short ID) among the request's projects.
func (m *Module) incident(ctx context.Context, id string) (incidentJSON, error) {
	where, args := " AND i.id = $2", []any{id}
	if p, n, ok := kernel.ResolveShortID(id, shortTag, kernel.ProjectsFrom(ctx)); ok {
		where, args = " AND i.project_id = $2 AND i.number = $3", []any{p.ID, n}
	} else if !uuidRe.MatchString(id) {
		return incidentJSON{}, errIncidentNotFound
	}
	list, err := m.queryIncidents(ctx, where, args...)
	if err != nil {
		return incidentJSON{}, err
	}
	if len(list) == 0 {
		return incidentJSON{}, errIncidentNotFound
	}
	return list[0], nil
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
