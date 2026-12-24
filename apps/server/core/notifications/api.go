// SPDX-License-Identifier: AGPL-3.0-only

package notifications

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Routes (all session-only: API tokens get 403):
//
//	GET  /notifications?before=&unread=1&limit=   -> {items, nextCursor, unread}  newest first, visible items only (item.actor: kernel.Person or null)
//	GET  /notifications/unread                    -> {count}                      for the bell
//	POST /notifications/read {ids} | {all: true}  -> {updated}
//	GET  /notifications/preferences               -> {categories: [{key, label, description, enabled}]}
//	PUT  /notifications/preferences {categories: {<key>: bool}} -> same
//	GET    /notifications/push                    -> {publicKey, devices: [{id, label, hideDetails, createdAt, lastSentAt, current}]}  signed-in devices only
//	POST   /notifications/push {endpoint, keys: {p256dh, auth}} -> 201 {id}       this browser (a PushSubscription), audited
//	POST   /notifications/push/renew (same body)  -> {renewed}                    binds a known browser to the current session
//	PUT    /notifications/push/{id} {hideDetails} -> 204
//	DELETE /notifications/push/{id}               -> 204                          audited
//	POST   /notifications/push/{id}/test          -> {ok, error?}
//
// Preferences are the user's own settings and reading is triage: neither is audited.

func (m *Module) Register(r *kernel.Router) error {
	r.User("GET", "/notifications", m.list)
	r.User("GET", "/notifications/unread", m.unread)
	r.User("POST", "/notifications/read", m.markRead)
	r.User("GET", "/notifications/preferences", m.preferences)
	r.User("PUT", "/notifications/preferences", m.savePreferences)
	r.User("GET", "/notifications/push", m.listDevices)
	r.User("POST", "/notifications/push", m.addDevice)
	r.User("POST", "/notifications/push/renew", m.renewDevice)
	r.User("PUT", "/notifications/push/{id}", m.updateDevice)
	r.User("DELETE", "/notifications/push/{id}", m.removeDevice)
	r.User("POST", "/notifications/push/{id}/test", m.testDevice)
	return nil
}

const (
	pageSize = 50
	maxCount = 1000 // the unread count stops here ("999+" in the UI)
	maxRead  = 200  // ids per read call
)

// visibility is what the reader may see now: account items, plus items whose (source, project)
// pair passes the source's overview.view permission for the reader's session (org policies apply).
type visibility struct {
	sources, projects []string // parallel: allowed (source, project ID) pairs
	project           map[string]kernel.Project
	org               map[string]kernel.Org
}

func (m *Module) visible(ctx context.Context, withOrgs bool) (visibility, error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	v := visibility{project: map[string]kernel.Project{}, org: map[string]kernel.Org{}}
	if m.ten == nil {
		return v, nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT DISTINCT org_id::text, source FROM notifications.items
		WHERE user_id = $1 AND org_id IS NOT NULL`, pr.UserID)
	type pair struct{ Org, Source string }
	pairs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pair])
	if err != nil {
		return v, fmt.Errorf("item sources: %w", err)
	}
	for _, p := range pairs {
		org := kernel.Org{ID: p.Org}
		if withOrgs {
			if _, ok := v.org[p.Org]; !ok {
				o, _, err := m.ten.OrgByID(ctx, p.Org)
				if err != nil && !errors.Is(err, kernel.ErrNotFound) {
					return v, err
				}
				v.org[p.Org] = o
			}
		}
		ps, err := m.ten.ProjectsWith(ctx, pr, p.Source+".overview.view", org)
		if errors.Is(err, kernel.ErrTwoFactorRequired) || errors.Is(err, kernel.ErrSignInMethod) {
			continue // the org's session policy is not met: its items stay hidden until it is
		}
		if err != nil {
			return v, err
		}
		for _, x := range ps {
			v.sources, v.projects = append(v.sources, p.Source), append(v.projects, x.ID)
			v.project[x.ID] = x
		}
	}
	return v, nil
}

const visibleSQL = ` AND (i.org_id IS NULL OR (i.source, i.project_id) IN (SELECT * FROM unnest($2::text[], $3::uuid[])))`

type ref struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type item struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	Event     string    `json:"event"`
	Category  string    `json:"category"`
	Severity  string    `json:"severity"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Path      string    `json:"path"`
	Count     int       `json:"count"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Read      bool      `json:"read"`
	Org       *ref      `json:"org"`
	Project   *ref      `json:"project"`
	// Actor caused the item (org items only): a former member without name once they left the org.
	Actor *kernel.Person `json:"actor"`
}

func (m *Module) unreadCount(ctx context.Context, v visibility) (int, error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	var n int
	err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM notifications.items i
		WHERE i.user_id = $1 AND i.read_at IS NULL`+visibleSQL+` LIMIT $4) x`, pr.UserID, v.sources, v.projects, maxCount).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("unread count: %w", err)
	}
	return n, nil
}

func (m *Module) unread(w http.ResponseWriter, r *http.Request) error {
	v, err := m.visible(r.Context(), false)
	if err != nil {
		return err
	}
	n, err := m.unreadCount(r.Context(), v)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]int{"count": n})
	return nil
}

// cursor is "<updatedAt RFC3339Nano>_<id>" of the last item of a page.
func parseCursor(s string) (time.Time, string, bool) {
	at, id, ok := strings.Cut(s, "_")
	t, err := time.Parse(time.RFC3339Nano, at)
	return t, id, ok && err == nil && uuidRe.MatchString(id)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	limit := pageSize
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > pageSize {
			return kernel.Invalid(map[string]string{"limit": fmt.Sprintf("must be 1 to %d", pageSize)})
		}
		limit = n
	}
	v, err := m.visible(ctx, true)
	if err != nil {
		return err
	}
	pr, _ := kernel.PrincipalFrom(ctx)
	sql := `SELECT i.id::text, i.source, i.event, i.category, i.severity, i.title, i.body, i.path, i.count, i.created_at,
			i.updated_at, i.read_at IS NOT NULL, COALESCE(i.org_id::text, ''), COALESCE(i.project_id::text, ''), COALESCE(i.actor_id::text, '')
		FROM notifications.items i WHERE i.user_id = $1` + visibleSQL
	args := []any{pr.UserID, v.sources, v.projects}
	if q.Get("unread") == "1" {
		sql += " AND i.read_at IS NULL"
	}
	if c := q.Get("before"); c != "" {
		at, id, ok := parseCursor(c)
		if !ok {
			return kernel.Invalid(map[string]string{"before": "must be a nextCursor from a previous page"})
		}
		args = append(args, at, id)
		sql += fmt.Sprintf(" AND (i.updated_at, i.id) < ($%d, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	sql += fmt.Sprintf(" ORDER BY i.updated_at DESC, i.id DESC LIMIT $%d", len(args))
	rows, _ := m.deps.Pool.Query(ctx, sql, args...)
	out := []item{}
	var it item
	var orgID, projectID, actorID string
	orgOf := map[*kernel.Person]string{} // actor -> org of its item
	if _, err := pgx.ForEachRow(rows, []any{&it.ID, &it.Source, &it.Event, &it.Category, &it.Severity, &it.Title, &it.Body, &it.Path,
		&it.Count, &it.CreatedAt, &it.UpdatedAt, &it.Read, &orgID, &projectID, &actorID}, func() error {
		it.Org, it.Project, it.Actor = nil, nil, nil
		if actorID != "" && orgID != "" {
			it.Actor = &kernel.Person{ID: actorID, Former: true}
			orgOf[it.Actor] = orgID
		}
		if o, ok := v.org[orgID]; ok && o.ID != "" {
			it.Org = &ref{Slug: o.Slug, Name: o.Name}
		}
		if p, ok := v.project[projectID]; ok {
			it.Project = &ref{Slug: p.Slug, Name: p.Name}
		}
		out = append(out, it)
		return nil
	}); err != nil {
		return fmt.Errorf("list notifications: %w", err)
	}
	if err := m.actors(ctx, orgOf); err != nil {
		return err
	}
	var next *string
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		c := last.UpdatedAt.UTC().Format(time.RFC3339Nano) + "_" + last.ID
		next = &c
	}
	n, err := m.unreadCount(ctx, v)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"items": out, "nextCursor": next, "unread": n})
	return nil
}

// actors names the actors who are still members of their item's org; the others stay Former
// (left the org or deleted), without name or avatar.
// ponytail: loads each org's member list per page; a batch membership check if orgs grow large.
func (m *Module) actors(ctx context.Context, orgOf map[*kernel.Person]string) error {
	if len(orgOf) == 0 || m.ten == nil || m.auth == nil {
		return nil
	}
	members := map[string]map[string]time.Time{}
	var ids []string
	for p, org := range orgOf {
		if _, ok := members[org]; !ok {
			ms, err := m.ten.MembersSince(ctx, org)
			if err != nil {
				return fmt.Errorf("actors: members: %w", err)
			}
			members[org] = ms
		}
		if _, ok := members[org][p.ID]; ok {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	users, err := m.auth.Users(ctx, ids)
	if err != nil {
		return fmt.Errorf("actors: users: %w", err)
	}
	for p, org := range orgOf {
		if u, ok := users[p.ID]; ok {
			if _, member := members[org][p.ID]; member {
				*p = kernel.Person{ID: p.ID, Name: cmp.Or(u.Name, "Unnamed member"), AvatarURL: u.AvatarURL}
			}
		}
	}
	return nil
}

func (m *Module) markRead(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		IDs []string `json:"ids"`
		All bool     `json:"all"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !in.All && (len(in.IDs) == 0 || len(in.IDs) > maxRead) {
		return kernel.Invalid(map[string]string{"ids": fmt.Sprintf("list 1 to %d notifications, or set all to true", maxRead)})
	}
	for _, id := range in.IDs {
		if !uuidRe.MatchString(id) {
			return kernel.Invalid(map[string]string{"ids": "must be notification IDs"})
		}
	}
	ctx := r.Context()
	v, err := m.visible(ctx, false)
	if err != nil {
		return err
	}
	pr, _ := kernel.PrincipalFrom(ctx)
	// Only the reader's own items they may see now, so the count reveals nothing about hidden ones.
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE notifications.items i SET read_at = now()
		WHERE i.user_id = $1 AND i.read_at IS NULL AND ($4 OR i.id = ANY($5::uuid[]))`+visibleSQL, pr.UserID, v.sources, v.projects, in.All, in.IDs)
	if err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]int64{"updated": tag.RowsAffected()})
	return nil
}

type preference struct {
	category
	Enabled bool `json:"enabled"`
}

func (m *Module) preferences(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT category FROM notifications.preferences WHERE user_id = $1 AND mode = 'off'`, pr.UserID)
	off, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("preferences: %w", err)
	}
	out := make([]preference, len(categories))
	for i, c := range categories {
		out[i] = preference{category: c, Enabled: true}
		for _, o := range off {
			if o == c.Key {
				out[i].Enabled = false
			}
		}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"categories": out})
	return nil
}

func (m *Module) savePreferences(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Categories map[string]bool `json:"categories"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Categories) == 0 {
		return kernel.Invalid(map[string]string{"categories": "set at least one category to true or false"})
	}
	bad := map[string]string{}
	for k := range in.Categories {
		if !validCategory(k) {
			bad["categories."+k] = "unknown category"
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	for k, on := range in.Categories {
		mode := "inbox"
		if !on {
			mode = "off"
		}
		if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO notifications.preferences (user_id, category, mode) VALUES ($1, $2, $3)
			ON CONFLICT (user_id, category) DO UPDATE SET mode = EXCLUDED.mode`, pr.UserID, k, mode); err != nil {
			return fmt.Errorf("save preference: %w", err)
		}
	}
	return m.preferences(w, r)
}
