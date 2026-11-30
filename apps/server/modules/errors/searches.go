// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Saved issue searches, shared within the organization: a name for the issue list's URL query
// string (q, status, level, env, sort, order, project). A search records the projects the
// request covered (those of ?project=, else all the creator could see) and is listed only to
// users who may see all of them; renaming and deleting need errors.views.manage on all of them.
//
//	GET    /searches                     -> {searches: SavedSearch[]} (by name; at most 500)  errors.overview.view
//	POST   /searches {name, query}       -> 201 {search}, audit errors.search.created         errors.views.manage
//	PATCH  /searches/{id} {name}         -> {search}, audit errors.search.renamed             errors.views.manage
//	DELETE /searches/{id}                -> 204, audit errors.search.deleted                  errors.views.manage

type SavedSearch struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Query     string    `json:"query"`
	Mine      bool      `json:"mine"` // created by the current user
	CreatedAt time.Time `json:"createdAt"`
}

const maxSearchesPerOrg = 500

var errSearchNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Saved search not found.")

func (m *Module) registerSearches(r *kernel.Router) {
	const manage = "errors.views.manage"
	r.OrgWide("GET", "/searches", "errors.overview.view", m.listSearches)
	r.OrgWide("POST", "/searches", manage, m.createSearch)
	r.OrgWide("PATCH", "/searches/{id}", manage, m.renameSearch)
	r.OrgWide("DELETE", "/searches/{id}", manage, m.deleteSearch)
}

func searchName(name string, bad map[string]string) string {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		bad["name"] = "must be one line of 1 to 100 characters"
	}
	return name
}

func (m *Module) listSearches(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, name, query, created_by IS NOT DISTINCT FROM $3::uuid, created_at FROM errors.saved_searches
		WHERE org_id = $1 AND projects <@ $2::uuid[] ORDER BY lower(name), id LIMIT $4`,
		kernel.OrgFrom(ctx).ID, kernel.ProjectIDs(ctx), pr.UserID, maxSearchesPerOrg)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SavedSearch])
	if err != nil {
		return fmt.Errorf("list searches: %w", err)
	}
	if list == nil {
		list = []SavedSearch{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"searches": list})
	return nil
}

func (m *Module) createSearch(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Name, Query string }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	name := searchName(in.Name, bad)
	query := strings.TrimPrefix(strings.TrimSpace(in.Query), "?")
	if len(query) > 4000 || strings.ContainsFunc(query, unicode.IsControl) {
		bad["query"] = "must be a URL query string of at most 4000 characters"
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	pr, _ := kernel.PrincipalFrom(ctx)
	var s SavedSearch
	err := m.deps.Pool.QueryRow(ctx, `INSERT INTO errors.saved_searches (org_id, name, query, created_by, projects)
		SELECT $1, $2, $3, $4, $5 WHERE (SELECT count(*) FROM errors.saved_searches WHERE org_id = $1) < $6
		RETURNING id::text, name, query, true, created_at`, org.ID, name, query, pr.UserID, kernel.ProjectIDs(ctx), maxSearchesPerOrg).
		Scan(&s.ID, &s.Name, &s.Query, &s.Mine, &s.CreatedAt)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusConflict, "limit", "This organization already has %d saved searches. Delete some first.", maxSearchesPerOrg)
	}
	if err != nil {
		return fmt.Errorf("create search: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.search.created", OrgID: org.ID, TargetType: "saved_search", TargetID: s.ID,
		Meta: map[string]any{"name": s.Name, "query": s.Query}})
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"search": s})
	return nil
}

func (m *Module) renameSearch(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Name string }
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	name := searchName(in.Name, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	pr, _ := kernel.PrincipalFrom(ctx)
	var s SavedSearch
	var old string
	err := m.deps.Pool.QueryRow(ctx, `UPDATE errors.saved_searches n SET name = $4 FROM errors.saved_searches o
		WHERE n.id = o.id AND n.org_id = $1 AND n.id::text = $2 AND n.projects <@ $3::uuid[]
		RETURNING n.id::text, n.name, n.query, n.created_by IS NOT DISTINCT FROM $5::uuid, n.created_at, o.name`,
		org.ID, r.PathValue("id"), kernel.ProjectIDs(ctx), name, pr.UserID).Scan(&s.ID, &s.Name, &s.Query, &s.Mine, &s.CreatedAt, &old)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errSearchNotFound
	}
	if err != nil {
		return fmt.Errorf("rename search: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.search.renamed", OrgID: org.ID, TargetType: "saved_search", TargetID: s.ID,
		Meta: map[string]any{"name": s.Name, "previousName": old}})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"search": s})
	return nil
}

func (m *Module) deleteSearch(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	id := r.PathValue("id")
	var name string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM errors.saved_searches WHERE org_id = $1 AND id::text = $2 AND projects <@ $3::uuid[] RETURNING name`,
		org.ID, id, kernel.ProjectIDs(ctx)).Scan(&name)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errSearchNotFound
	}
	if err != nil {
		return fmt.Errorf("delete search: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.search.deleted", OrgID: org.ID, TargetType: "saved_search", TargetID: id,
		Meta: map[string]any{"name": name}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
