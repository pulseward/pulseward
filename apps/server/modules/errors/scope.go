// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// The dashboard API is org-wide (kernel.Router.OrgWide): lists cover every project the user may
// see (narrowed by ?project=<slug>), and an issue is addressed by its short ID <PROJECT>-<number>
// (WEB-42), which names its project. Per-project configuration (source maps, settings)
// stays on Project routes.

type issueProjectKey struct{}

// shortID is how an issue is shown and addressed: the upper-case project slug and its number.
func shortID(projectSlug string, number int64) string {
	return strings.ToUpper(projectSlug) + "-" + strconv.FormatInt(number, 10)
}

// resolveShortID finds the project and number of s (case-insensitive) among projects.
func resolveShortID(s string, projects []kernel.Project) (kernel.Project, int64, bool) {
	i := strings.LastIndexByte(s, '-')
	if i < 1 || !issueNumberRe.MatchString(s[i+1:]) {
		return kernel.Project{}, 0, false
	}
	n, err := strconv.ParseInt(s[i+1:], 10, 64)
	slug := strings.ToLower(s[:i])
	for _, p := range projects {
		if p.Slug == slug && err == nil {
			return p, n, true
		}
	}
	return kernel.Project{}, 0, false
}

// inIssue wraps an OrgWide /issues/{issue}/... handler: it resolves the short ID among the
// route's projects (unknown or hidden: 404) and hands the handler that project (project(ctx))
// and the number as the {number} path value.
func inIssue(h kernel.HandlerFunc) kernel.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		p, n, ok := resolveShortID(r.PathValue("issue"), kernel.ProjectsFrom(r.Context()))
		if !ok {
			return errIssueNotFound
		}
		r = r.WithContext(context.WithValue(r.Context(), issueProjectKey{}, p))
		r.SetPathValue("number", strconv.FormatInt(n, 10))
		return h(w, r)
	}
}

// project is the request's single project: the issue's on /issues/{issue} routes, else the
// route's (Project and ingest routes). Zero on org-wide lists: use inScope there.
func project(ctx context.Context) kernel.Project {
	if p, ok := ctx.Value(issueProjectKey{}).(kernel.Project); ok {
		return p
	}
	return kernel.ProjectFrom(ctx)
}

// inScope is the SQL condition restricting col to the request's projects: the issue's project on
// issue routes, else every project of the OrgWide route.
func inScope(ctx context.Context, a *args, col string) string {
	if p, ok := ctx.Value(issueProjectKey{}).(kernel.Project); ok {
		return col + " = " + a.add(p.ID)
	}
	return col + " = ANY(" + a.add(kernel.ProjectIDs(ctx)) + ")"
}

// projectByID returns the request's project with that ID (rows carry project_id, the dashboard
// wants the slug).
func projectByID(ctx context.Context, id string) kernel.Project {
	if p := project(ctx); p.ID == id {
		return p
	}
	for _, p := range kernel.ProjectsFrom(ctx) {
		if p.ID == id {
			return p
		}
	}
	return kernel.Project{ID: id}
}

// resolveShortIDs groups short IDs by their project among the route's projects; unknown, hidden
// and malformed ones are skipped (a hidden project must look like a missing issue).
func resolveShortIDs(ctx context.Context, ids []string) map[kernel.Project][]int64 {
	out := map[kernel.Project][]int64{}
	for _, s := range ids {
		if p, n, ok := resolveShortID(strings.TrimSpace(s), kernel.ProjectsFrom(ctx)); ok {
			out[p] = append(out[p], n)
		}
	}
	return out
}
