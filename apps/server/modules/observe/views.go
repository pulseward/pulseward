package observe

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Saved searches: a name for a page's URL query string (filters, time range), shared within the
// organization. Listing needs observe.overview.view, saving and deleting observe.views.manage.
//
//	GET    /views?page=        -> {views: SavedView[]} (by page, name; at most 500)
//	POST   /views {page, name, query} -> 201 {view}
//	DELETE /views/{id}         -> 204

type SavedView struct {
	ID        string    `json:"id"`
	Page      string    `json:"page"`
	Name      string    `json:"name"`
	Query     string    `json:"query"`
	CreatedAt time.Time `json:"createdAt"`
}

var viewPages = []string{"logs", "traces", "metrics", "services", "servicemap"}

const maxViewsPerOrg = 500

func (m *Module) listViews(w http.ResponseWriter, r *http.Request) error {
	page := r.URL.Query().Get("page")
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT id::text, page, name, query, created_at FROM observe.saved_views
		WHERE org_id = $1 AND ($2 = '' OR page = $2) ORDER BY page, lower(name), id LIMIT $3`, kernel.OrgFrom(r.Context()).ID, page, maxViewsPerOrg)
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
	if in.Name == "" || len(in.Name) > 100 {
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
	err := m.deps.Pool.QueryRow(ctx, `INSERT INTO observe.saved_views (org_id, page, name, query, created_by)
		SELECT $1, $2, $3, $4, $5 WHERE (SELECT count(*) FROM observe.saved_views WHERE org_id = $1) < $6
		RETURNING id::text, page, name, query, created_at`, org.ID, in.Page, in.Name, clean(in.Query, 4000), pr.UserID, maxViewsPerOrg).
		Scan(&v.ID, &v.Page, &v.Name, &v.Query, &v.CreatedAt)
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
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	id := r.PathValue("id")
	var name string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM observe.saved_views WHERE org_id = $1 AND id::text = $2 RETURNING name`, org.ID, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Saved view not found.")
	}
	if err != nil {
		return fmt.Errorf("delete view: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.view.deleted", OrgID: org.ID, TargetType: "saved_view", TargetID: id,
		Meta: map[string]any{"name": name}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
