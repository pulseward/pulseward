package errors

import (
	"net/http"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// registerAPI mounts the dashboard API under /api/v1/orgs/{org}/projects/{project}/errors.
// Contract (apps/web/src/modules/errors/types.ts mirrors it). Every route takes ?env=<name> to
// restrict to one environment; unknown environments simply match nothing. Lists use keyset
// pagination: ?cursor=<nextCursor>&limit=<1..100, default 25>.
//
//	GET    /overview                      -> Overview
//	GET    /issues?status=&level=&q=&sort= -> {issues: Issue[], nextCursor}
//	       status: unresolved (default) | resolved | ignored | all; sort: lastSeen (default) | firstSeen | events
//	       q: substring of title or culprit (case-insensitive)
//	GET    /issues/{number}               -> IssueDetail
//	PATCH  /issues/{number} {status}      -> {issue: Issue}                   errors.issues.manage
//	DELETE /issues/{number}               -> 204, audit errors.issue.deleted  errors.settings.manage
//	GET    /issues/{number}/events        -> {events: EventSummary[], nextCursor}
//	GET    /issues/{number}/events/{id}   -> {event: Event, prevEventId, nextEventId}
//	       id: 32 hex event ID, "latest" or "oldest"; prev = older, next = newer
//	GET    /events?q=                     -> {events: (EventSummary + issueNumber, issueTitle)[], nextCursor}
//	GET    /releases                      -> {releases: Release[]}
func (m *Module) registerAPI(r *kernel.Router) {
	r.Project("GET", "/overview", "errors.overview.view", m.overview)
}

func (m *Module) overview(w http.ResponseWriter, r *http.Request) error {
	var env *string // null = all environments
	if e := r.URL.Query().Get("env"); e != "" {
		env = &e
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"module":      "errors",
		"project":     kernel.ProjectFrom(r.Context()).Slug,
		"environment": env,
	})
	return nil
}
