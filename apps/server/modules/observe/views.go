// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Saved searches: a name for a page's URL query string (filters, time range). A view records the
// projects the request covered (one with ?project=, else all the creator could see) and is
// listed only to users who may see all of them. Saving and deleting one's own views needs
// observe.views.manage; deleting someone else's needs observe.settings.manage on all its projects.
//
//	GET    /views?page=        -> {views: SavedView[]} (by page, name; at most 500)
//	POST   /views {page, name, query} -> 201 {view}            audit observe.view.created
//	DELETE /views/{id}         -> 204 (own views)               audit observe.view.deleted
//	DELETE /views/{id}/any     -> 204 (moderation)              audit observe.view.deleted

type SavedView struct {
	ID        string    `json:"id"`
	Mine      bool      `json:"mine"` // created by the current user (may delete it)
	Page      string    `json:"page"`
	Name      string    `json:"name"`
	Query     string    `json:"query"`
	CreatedAt time.Time `json:"createdAt"`
}

var viewPages = []string{"logs", "traces", "metrics", "services", "servicemap"}

const maxViewsPerOrg = 500

func (m *Module) listViews(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	page := r.URL.Query().Get("page")
	pr, _ := kernel.PrincipalFrom(ctx)
	rows, _ := m.db(ctx).Query(ctx, `SELECT id::text, created_by IS NOT DISTINCT FROM $4::uuid, page, name, query, created_at FROM observe.saved_views
		WHERE org_id = $1 AND ($2 = '' OR page = $2) AND projects <@ $5::uuid[] ORDER BY page, lower(name), id LIMIT $3`,
		kernel.OrgFrom(ctx).ID, page, maxViewsPerOrg, pr.UserID, kernel.ProjectIDs(ctx))
	views, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SavedView])
	if err != nil {
		return fmt.Errorf("list views: %w", err)
	}
	if views == nil {
		views = []SavedView{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"views": views})
	return nil
}

func (m *Module) createView(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Page, Name, Query string }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.Name, in.Query = strings.TrimSpace(in.Name), strings.TrimPrefix(in.Query, "?")
	bad := map[string]string{}
	if !slices.Contains(viewPages, in.Page) {
		bad["page"] = "is not an Observe page"
	}
	if in.Name == "" || len(in.Name) > 100 || !validText(in.Name) {
		bad["name"] = "must be 1 to 100 characters"
	}
	if len(in.Query) > 4000 {
		bad["query"] = "is too long"
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	pr, _ := kernel.PrincipalFrom(ctx)
	var v SavedView
	err := m.deps.Pool.QueryRow(ctx, `INSERT INTO observe.saved_views (org_id, page, name, query, created_by, projects)
		SELECT $1, $2, $3, $4, $5, $7 WHERE (SELECT count(*) FROM observe.saved_views WHERE org_id = $1) < $6
		RETURNING id::text, true, page, name, query, created_at`, org.ID, in.Page, in.Name, clean(in.Query, 4000), pr.UserID, maxViewsPerOrg, kernel.ProjectIDs(ctx)).
		Scan(&v.ID, &v.Mine, &v.Page, &v.Name, &v.Query, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusConflict, "limit", "This organization already has %d saved views.", maxViewsPerOrg)
	}
	if err != nil {
		return fmt.Errorf("create view: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.view.created", OrgID: org.ID, TargetType: "saved_view", TargetID: v.ID,
		Meta: map[string]any{"page": v.Page, "name": v.Name}})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"view": v})
	return nil
}

func (m *Module) deleteView(w http.ResponseWriter, r *http.Request) error {
	return m.removeView(w, r, true)
}

// deleteAnyView is the moderation route: its permission is observe.settings.manage, and
// kernel.ProjectIDs holds the projects where the user has it.
func (m *Module) deleteAnyView(w http.ResponseWriter, r *http.Request) error {
	return m.removeView(w, r, false)
}

func (m *Module) removeView(w http.ResponseWriter, r *http.Request, own bool) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	pr, _ := kernel.PrincipalFrom(ctx)
	id := r.PathValue("id")
	var name string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM observe.saved_views WHERE org_id = $1 AND id::text = $2 AND projects <@ $3::uuid[]
		AND (NOT $4 OR created_by = $5::uuid) RETURNING name`, org.ID, id, kernel.ProjectIDs(ctx), own, pr.UserID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Saved view not found.")
	}
	if err != nil {
		return fmt.Errorf("delete view: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.view.deleted", OrgID: org.ID, TargetType: "saved_view", TargetID: id,
		Meta: map[string]any{"name": name, "own": own}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
