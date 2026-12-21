// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pulseward/pulseward/apps/server/internal/password"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Status pages. Managed org-wide; served publicly (no authentication) at
// GET /api/v1/uptime/public/status-pages/{slug} for the SPA page /status/{slug}. The public shape
// carries only what was chosen for the page: display names, groups, statuses, daily uptime and
// the posts written for it. Never monitor targets, causes, messages, IDs or project names.
// Pages can be restricted to a password or to members (access.go).
// PageInput also sets the page's custom domain (domains.go) and whether visitors may subscribe
// by email (subscribers.go).
//
//	GET    /status-pages                           -> {pages}                     uptime.monitors.view
//	POST   /status-pages        PageInput          -> 201 {page}                  uptime.statuspages.manage, audit uptime.status_page.created
//	GET    /status-pages/{id}                      -> {page}                      uptime.monitors.view
//	PUT    /status-pages/{id}   PageInput          -> {page}                      audit uptime.status_page.updated
//	DELETE /status-pages/{id}                      -> 204                         audit uptime.status_page.deleted
//	GET    /status-pages/{id}/preview              -> PublicPage (also unpublished)
//	GET    /status-pages/{id}/posts?before=        -> {posts, nextCursor}         uptime.monitors.view, newest first
//	POST   /status-pages/{id}/posts {title, impact, status, body}  -> 201 {post}  audit uptime.status_post.created
//	POST   /status-pages/{id}/posts/{post}/updates {status, body}  -> 201 {post}  audit uptime.status_post.updated
//	PUT    /status-pages/{id}/posts/{post} {title, impact}         -> {post}      audit uptime.status_post.edited (corrections, no mail)
//	PUT    /status-pages/{id}/posts/{post}/updates/{update} {body} -> {post}      audit uptime.status_post_update.edited (no mail)
//	DELETE /status-pages/{id}/posts/{post}                         -> 204         audit uptime.status_post.deleted
//	GET    /api/v1/uptime/public/status-pages/{slug}/history?before=  -> {title, logoUrl, posts, nextCursor}  public incident history
func (m *Module) registerStatusAPI(r *kernel.Router) {
	const view, manage = "uptime.monitors.view", "uptime.statuspages.manage"
	r.OrgWide("GET", "/status-pages", view, m.listPages)
	r.OrgWide("POST", "/status-pages", manage, m.savePage)
	r.OrgWide("GET", "/status-pages/{id}", view, m.getPage)
	r.OrgWide("PUT", "/status-pages/{id}", manage, m.savePage)
	r.OrgWide("DELETE", "/status-pages/{id}", manage, m.deletePage)
	r.OrgWide("GET", "/status-pages/{id}/preview", view, m.previewPage)
	r.OrgWide("GET", "/status-pages/{id}/posts", view, m.listPosts)
	r.OrgWide("POST", "/status-pages/{id}/posts", manage, m.createPost)
	r.OrgWide("POST", "/status-pages/{id}/posts/{post}/updates", manage, m.addPostUpdate)
	r.OrgWide("PUT", "/status-pages/{id}/posts/{post}", manage, m.editPost)
	r.OrgWide("PUT", "/status-pages/{id}/posts/{post}/updates/{update}", manage, m.editPostUpdate)
	r.OrgWide("DELETE", "/status-pages/{id}/posts/{post}", manage, m.deletePost)
	r.PublicOrUser("/public/status-pages/{slug}", m.publicPage)
	r.PublicOrUser("/public/status-pages/{slug}/history", m.publicHistory)
	r.Public("POST", "/public/status-pages/{slug}/unlock", m.unlockPage)
	m.registerDomainAPI(r)
	m.registerSubscriberAPI(r)
}

type pageMonitorJSON struct {
	MonitorID   string `json:"monitorId"`
	DisplayName string `json:"displayName"`
	Group       string `json:"group"`
}

type postUpdateJSON struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

type postJSON struct {
	ID         string           `json:"id"`
	Title      string           `json:"title"`
	Impact     string           `json:"impact"` // none (announcement) | minor | major | maintenance
	CreatedAt  time.Time        `json:"createdAt"`
	ResolvedAt *time.Time       `json:"resolvedAt"`
	Updates    []postUpdateJSON `json:"updates"` // oldest first
}

type pageJSON struct {
	ID          string            `json:"id"`
	Project     string            `json:"project"`
	Slug        string            `json:"slug"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	LogoURL     string            `json:"logoUrl"`
	Footer      string            `json:"footer"`
	ShowCert    bool              `json:"showCertExpiry"`
	Published   bool              `json:"published"`
	Domain      string            `json:"domain"`        // "" = none; served at its root (domains.go)
	Subscribe   bool              `json:"subscriptions"` // visitors may subscribe by email
	Subscribers int               `json:"subscribers"`   // confirmed
	Access      string            `json:"access"`        // public | password | members (access.go)
	CreatedAt   time.Time         `json:"createdAt"`
	UpdatedAt   time.Time         `json:"updatedAt"`
	Monitors    []pageMonitorJSON `json:"monitors"`
	Posts       []postJSON        `json:"posts,omitempty" db:"-"` // detail only: the 50 most recent (older: GET /status-pages/{id}/posts)
}

var errPageMissing = kernel.Errorf(http.StatusNotFound, "not_found", "Status page not found.")

func (m *Module) loadPages(ctx context.Context, where string, args ...any) ([]pageJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT p.id::text, p.project_id::text, p.slug, p.title, p.description, p.logo_url, p.footer, p.show_cert_expiry, p.published,
			coalesce(p.domain, ''), p.subscriptions, (SELECT count(*)::int FROM uptime.status_subscribers u WHERE u.page_id = p.id AND u.confirmed_at IS NOT NULL), p.access,
			p.created_at, p.updated_at, coalesce((SELECT json_agg(json_build_object('monitorId', s.monitor_id, 'displayName', s.display_name,
				'group', s.group_name) ORDER BY s.position) FROM uptime.status_page_monitors s WHERE s.page_id = p.id), '[]')
		FROM uptime.status_pages p WHERE p.project_id = ANY($1)`+where+` ORDER BY lower(p.title), p.id`, append([]any{kernel.ProjectIDs(ctx)}, args...)...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pageJSON])
	if err != nil {
		return nil, fmt.Errorf("list pages: %w", err)
	}
	slugs := kernel.ProjectSlugs(ctx)
	for i := range list {
		list[i].Project = slugs[list[i].Project]
	}
	return list, nil
}

func (m *Module) loadPage(ctx context.Context, id string) (pageJSON, error) {
	if !uuidRe.MatchString(id) {
		return pageJSON{}, errPageMissing
	}
	list, err := m.loadPages(ctx, " AND p.id = $2", id)
	if err != nil {
		return pageJSON{}, err
	}
	if len(list) == 0 {
		return pageJSON{}, errPageMissing
	}
	return list[0], nil
}

func (m *Module) listPages(w http.ResponseWriter, r *http.Request) error {
	list, err := m.loadPages(r.Context(), "")
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"pages": nonNil(list)})
	return nil
}

// posts returns up to limit posts of the page, newest first.
func (m *Module) posts(ctx context.Context, pageID string, limit int, where string, args ...any) ([]postJSON, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT p.id::text, p.title, p.impact, p.created_at, p.resolved_at,
			coalesce((SELECT json_agg(json_build_object('id', u.id, 'status', u.status, 'body', u.body, 'createdAt', u.created_at) ORDER BY u.created_at)
				FROM uptime.status_post_updates u WHERE u.post_id = p.id), '[]')
		FROM uptime.status_posts p WHERE p.page_id = $1`+where+` ORDER BY p.created_at DESC, p.id DESC LIMIT `+strconv.Itoa(limit), append([]any{pageID}, args...)...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[postJSON])
	if err != nil {
		return nil, fmt.Errorf("list posts: %w", err)
	}
	return nonNil(list), nil
}

const (
	maxPagePosts = 50 // posts in the editor's first page, on the public page and in the feed
	historyPage  = 20 // posts per page of the incident history
)

// postPage is one keyset page of the page's posts, newest first; before is a nextCursor.
func (m *Module) postPage(ctx context.Context, pageID, before string) ([]postJSON, *string, error) {
	where, args := "", []any{}
	if before != "" {
		ts, id, _ := strings.Cut(before, "_")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil || !uuidRe.MatchString(id) {
			return nil, nil, kernel.Invalid(map[string]string{"before": "must be a cursor from nextCursor"})
		}
		where, args = " AND (p.created_at, p.id) < ($2, $3::uuid)", []any{t, id}
	}
	list, err := m.posts(ctx, pageID, historyPage, where, args...)
	if err != nil {
		return nil, nil, err
	}
	var next *string
	if len(list) == historyPage {
		last := list[len(list)-1]
		c := last.CreatedAt.UTC().Format(time.RFC3339Nano) + "_" + last.ID
		next = &c
	}
	return list, next, nil
}

func (m *Module) listPosts(w http.ResponseWriter, r *http.Request) error {
	p, err := m.loadPage(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	list, next, err := m.postPage(r.Context(), p.ID, r.URL.Query().Get("before"))
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"posts": list, "nextCursor": next})
	return nil
}

// publicHistory is the public incident history (archive) of a published page: every post, newest first.
func (m *Module) publicHistory(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	v, err := m.visiblePage(w, r)
	if err != nil {
		return err
	}
	var title, logo string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT title, logo_url FROM uptime.status_pages WHERE id = $1`, v.id).Scan(&title, &logo); err != nil {
		return fmt.Errorf("load page: %w", err)
	}
	list, next, err := m.postPage(ctx, v.id, r.URL.Query().Get("before"))
	if err != nil {
		return err
	}
	v.cache(w, 60)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"title": title, "logoUrl": logo, "posts": list, "nextCursor": next})
	return nil
}

func (m *Module) getPage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if p.Posts, err = m.posts(ctx, p.ID, maxPagePosts, ""); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"page": p, "mailEnabled": m.mailOn()})
	return nil
}

type pageInput struct {
	Project     string            `json:"project"` // create only
	Slug        string            `json:"slug"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	LogoURL     string            `json:"logoUrl"`
	Footer      string            `json:"footer"`
	ShowCert    bool              `json:"showCertExpiry"`
	Published   bool              `json:"published"`
	Domain      string            `json:"domain"`
	Subscribe   *bool             `json:"subscriptions"` // nil: unchanged (new pages: on)
	Access      string            `json:"access"`        // "": unchanged (new pages: public)
	Password    string            `json:"password"`      // access password; "": unchanged
	Monitors    []pageMonitorJSON `json:"monitors"`
}

var pageSlugRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{1,58}[a-z0-9])$`)

func (m *Module) savePage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var cur *pageJSON
	if id := r.PathValue("id"); id != "" {
		p, err := m.loadPage(ctx, id)
		if err != nil {
			return err
		}
		cur = &p
	}
	var in pageInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Title, in.Slug, in.LogoURL = strings.TrimSpace(in.Title), strings.TrimSpace(in.Slug), strings.TrimSpace(in.LogoURL)
	checkName(bad, "title", in.Title, 100)
	if !pageSlugRe.MatchString(in.Slug) {
		bad["slug"] = "must be 3 to 60 lowercase letters, digits or dashes"
	}
	if len(in.Description) > 2000 {
		bad["description"] = "must be at most 2000 characters"
	}
	if len(in.Footer) > 1000 {
		bad["footer"] = "must be at most 1000 characters"
	}
	if in.LogoURL != "" {
		if u, err := url.Parse(in.LogoURL); err != nil || u.Scheme != "https" || u.Host == "" || len(in.LogoURL) > 2048 {
			bad["logoUrl"] = "must be an https:// URL"
		}
	}
	if msg := m.checkDomain(&in.Domain); msg != "" {
		bad["domain"] = msg
	} else if in.Domain != "" && (cur == nil || cur.Domain != in.Domain) {
		if msg := m.newDomain(r, in.Domain); msg != "" {
			bad["domain"] = msg
		}
	}
	subscribe := in.Subscribe == nil || *in.Subscribe
	if in.Subscribe == nil && cur != nil {
		subscribe = cur.Subscribe
	}
	m.checkAccess(&in, cur, &subscribe, bad)
	var projectID string
	if cur == nil {
		projectID = pickProject(ctx, in.Project, bad).ID
	} else {
		for _, p := range kernel.ProjectsFrom(ctx) {
			if p.Slug == cur.Project {
				projectID = p.ID
			}
		}
	}
	if len(in.Monitors) > 100 {
		bad["monitors"] = "at most 100 monitors"
	}
	var ids []string
	for i := range in.Monitors {
		pm := &in.Monitors[i]
		pm.DisplayName, pm.Group = strings.TrimSpace(pm.DisplayName), strings.TrimSpace(pm.Group)
		checkName(bad, fmt.Sprintf("monitors.%d.displayName", i), pm.DisplayName, 100)
		if len(pm.Group) > 100 {
			bad[fmt.Sprintf("monitors.%d.group", i)] = "must be at most 100 characters"
		}
		if !uuidRe.MatchString(pm.MonitorID) || slices.Contains(ids, pm.MonitorID) {
			bad["monitors"] = "must list each monitor once"
		}
		ids = append(ids, pm.MonitorID)
	}
	if len(bad) == 0 && len(ids) > 0 {
		var n int
		if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.monitors WHERE project_id = $1 AND id = ANY($2)`, projectID, ids).Scan(&n); err != nil {
			return fmt.Errorf("check monitors: %w", err)
		}
		if n != len(ids) {
			bad["monitors"] = "must be monitors of the page's project"
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var id, hash string
	if in.Password != "" {
		hash = password.Hash(in.Password)
	}
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var err error
		if cur == nil {
			err = tx.QueryRow(ctx, `INSERT INTO uptime.status_pages (project_id, slug, title, description, logo_url, published, footer, show_cert_expiry,
				domain, subscriptions, access, password_hash, org_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), $10, $11, $12, $13) RETURNING id::text`, projectID, in.Slug, in.Title,
				in.Description, in.LogoURL, in.Published, in.Footer, in.ShowCert, in.Domain, subscribe, in.Access, hash, kernel.OrgFrom(ctx).ID).Scan(&id)
		} else {
			id = cur.ID
			_, err = tx.Exec(ctx, `UPDATE uptime.status_pages SET slug = $2, title = $3, description = $4, logo_url = $5, published = $6,
				footer = $7, show_cert_expiry = $8, domain = nullif($9, ''), subscriptions = $10,
				access = $11, password_hash = CASE WHEN $11 <> 'password' THEN '' WHEN $12 <> '' THEN $12 ELSE password_hash END, updated_at = now() WHERE id = $1`, id, in.Slug, in.Title,
				in.Description, in.LogoURL, in.Published, in.Footer, in.ShowCert, in.Domain, subscribe, in.Access, hash)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uptime.status_page_monitors WHERE page_id = $1`, id); err != nil {
			return err
		}
		for i, pm := range in.Monitors {
			if _, err := tx.Exec(ctx, `INSERT INTO uptime.status_page_monitors (page_id, monitor_id, group_name, display_name, position)
				VALUES ($1, $2, $3, $4, $5)`, id, pm.MonitorID, pm.Group, pm.DisplayName, i); err != nil {
				return err
			}
		}
		return nil
	})
	if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && pe.Code == "23505" {
		if pe.ConstraintName == "status_pages_domain_idx" {
			return kernel.Invalid(map[string]string{"domain": "is used by another status page"})
		}
		return kernel.Invalid(map[string]string{"slug": "is taken"})
	}
	if err != nil {
		return fmt.Errorf("save page: %w", err)
	}
	m.hosts.reset()
	action, status := "uptime.status_page.updated", http.StatusOK
	if cur == nil {
		action, status = "uptime.status_page.created", http.StatusCreated
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: kernel.OrgFrom(ctx).ID, ProjectID: projectID, TargetType: "uptime_status_page",
		TargetID: id, Meta: map[string]any{"slug": in.Slug, "title": in.Title, "published": in.Published, "monitors": len(in.Monitors),
			"domain": in.Domain, "subscriptions": subscribe, "access": in.Access, "passwordChanged": hash != ""}})
	p, err := m.loadPage(ctx, id)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, status, map[string]any{"page": p})
	return nil
}

func (m *Module) pageProject(ctx context.Context, p pageJSON) string {
	for _, x := range kernel.ProjectsFrom(ctx) {
		if x.Slug == p.Project {
			return x.ID
		}
	}
	return ""
}

func (m *Module) deletePage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.status_pages WHERE id = $1`, p.ID); err != nil {
		return fmt.Errorf("delete page: %w", err)
	}
	m.hosts.reset()
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_page.deleted", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_page", TargetID: p.ID, Meta: map[string]any{"slug": p.Slug, "title": p.Title}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var (
	impacts      = []string{"none", "minor", "major", "maintenance"}
	postStatuses = []string{"investigating", "identified", "monitoring", "resolved", "update"}
)

func validPost(bad map[string]string, title, impact string) {
	checkName(bad, "title", title, 200)
	if !slices.Contains(impacts, impact) {
		bad["impact"] = "must be none, minor, major or maintenance"
	}
}

func validUpdate(bad map[string]string, status, body string) {
	if !slices.Contains(postStatuses, status) {
		bad["status"] = "must be investigating, identified, monitoring, resolved or update"
	}
	if strings.TrimSpace(body) == "" {
		bad["body"] = "is required"
	} else if len(body) > 5000 {
		bad["body"] = "must be at most 5000 characters"
	}
}

func (m *Module) createPost(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in struct {
		Title  string `json:"title"`
		Impact string `json:"impact"`
		Status string `json:"status"`
		Body   string `json:"body"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Title = strings.TrimSpace(in.Title)
	validPost(bad, in.Title, in.Impact)
	validUpdate(bad, in.Status, in.Body)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var postID string
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO uptime.status_posts (page_id, title, impact, resolved_at)
			VALUES ($1, $2, $3, CASE WHEN $4 = 'resolved' THEN now() END) RETURNING id::text`, p.ID, in.Title, in.Impact, in.Status).Scan(&postID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO uptime.status_post_updates (post_id, status, body) VALUES ($1, $2, $3)`, postID, in.Status, strings.TrimSpace(in.Body))
		return err
	})
	if err != nil {
		return fmt.Errorf("create post: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_post.created", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_post", TargetID: postID, Meta: map[string]any{"page": p.Slug, "title": in.Title, "impact": in.Impact}})
	m.mailPost(ctx, p, in.Title, in.Status, in.Body)
	return m.writePost(ctx, w, p.ID, postID, http.StatusCreated)
}

func (m *Module) writePost(ctx context.Context, w http.ResponseWriter, pageID, postID string, status int) error {
	list, err := m.posts(ctx, pageID, 1, " AND p.id = $2", postID)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	kernel.WriteJSON(w, status, map[string]any{"post": list[0]})
	return nil
}

func (m *Module) addPostUpdate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	postID := r.PathValue("post")
	if !uuidRe.MatchString(postID) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	var in struct {
		Status string `json:"status"`
		Body   string `json:"body"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	validUpdate(bad, in.Status, in.Body)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var title string
	found := false
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE uptime.status_posts SET resolved_at = CASE WHEN $3 = 'resolved' THEN coalesce(resolved_at, now()) ELSE NULL END
			WHERE id = $1 AND page_id = $2 RETURNING title`, postID, p.ID, in.Status).Scan(&title)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		_, err = tx.Exec(ctx, `INSERT INTO uptime.status_post_updates (post_id, status, body) VALUES ($1, $2, $3)`, postID, in.Status, strings.TrimSpace(in.Body))
		return err
	})
	if err != nil {
		return fmt.Errorf("add update: %w", err)
	}
	if !found {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_post.updated", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_post", TargetID: postID, Meta: map[string]any{"page": p.Slug, "status": in.Status}})
	m.mailPost(ctx, p, title, in.Status, in.Body)
	return m.writePost(ctx, w, p.ID, postID, http.StatusCreated)
}

// editPost corrects a post's title and impact (no mail: subscribers got the original).
func (m *Module) editPost(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	postID := r.PathValue("post")
	if !uuidRe.MatchString(postID) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	var in struct {
		Title  string `json:"title"`
		Impact string `json:"impact"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Title = strings.TrimSpace(in.Title)
	validPost(bad, in.Title, in.Impact)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.status_posts SET title = $3, impact = $4 WHERE id = $1 AND page_id = $2`, postID, p.ID, in.Title, in.Impact)
	if err != nil {
		return fmt.Errorf("edit post: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_post.edited", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_post", TargetID: postID, Meta: map[string]any{"page": p.Slug, "title": in.Title, "impact": in.Impact}})
	return m.writePost(ctx, w, p.ID, postID, http.StatusOK)
}

// editPostUpdate corrects the text of one update of a post (no mail).
func (m *Module) editPostUpdate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	postID, updateID := r.PathValue("post"), r.PathValue("update")
	if !uuidRe.MatchString(postID) || !uuidRe.MatchString(updateID) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Update not found.")
	}
	var in struct {
		Body string `json:"body"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	validUpdate(bad, "update", in.Body)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.status_post_updates u SET body = $4 FROM uptime.status_posts p
		WHERE u.id = $1 AND u.post_id = $2 AND p.id = u.post_id AND p.page_id = $3`, updateID, postID, p.ID, strings.TrimSpace(in.Body))
	if err != nil {
		return fmt.Errorf("edit update: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Update not found.")
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_post_update.edited", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_post", TargetID: postID, Meta: map[string]any{"page": p.Slug, "update": updateID}})
	return m.writePost(ctx, w, p.ID, postID, http.StatusOK)
}

func (m *Module) deletePost(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.loadPage(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	postID := r.PathValue("post")
	if !uuidRe.MatchString(postID) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	var title string
	err = m.deps.Pool.QueryRow(ctx, `DELETE FROM uptime.status_posts WHERE id = $1 AND page_id = $2 RETURNING title`, postID, p.ID).Scan(&title)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Post not found.")
	}
	if err != nil {
		return fmt.Errorf("delete post: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.status_post.deleted", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: m.pageProject(ctx, p),
		TargetType: "uptime_status_post", TargetID: postID, Meta: map[string]any{"page": p.Slug, "title": title}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Public page.

type publicDay struct {
	Day    string   `json:"day"`
	Uptime *float64 `json:"uptime"`
}

type publicMonitor struct {
	Name     string      `json:"name"`
	Status   string      `json:"status"` // up | down | degraded | maintenance | pending | paused
	Uptime90 *float64    `json:"uptime90"`
	Days     []publicDay `json:"days"`               // 90, oldest first
	CertDays *int        `json:"certDays,omitempty"` // only with the page's showCertExpiry
}

type publicGroup struct {
	Name     string          `json:"name"` // "" = ungrouped
	Monitors []publicMonitor `json:"monitors"`
}

type publicMaintenance struct {
	Title    string     `json:"title"`
	StartsAt time.Time  `json:"startsAt"`
	EndsAt   *time.Time `json:"endsAt"`   // null = until further notice
	Monitors []string   `json:"monitors"` // display names
}

type publicPageJSON struct {
	Title       string              `json:"title"`
	Description string              `json:"description"`
	LogoURL     string              `json:"logoUrl"`
	Footer      string              `json:"footer"`
	Status      string              `json:"status"` // operational | degraded | partial_outage | major_outage | maintenance
	Groups      []publicGroup       `json:"groups"`
	Posts       []postJSON          `json:"posts"` // open ones and those resolved in the last 14 days
	Maintenance []publicMaintenance `json:"maintenance"`
	Subscribe   bool                `json:"subscribe"` // the page offers email subscriptions
	Private     bool                `json:"private"`   // needs a password or membership, so feed readers cannot follow it
	GeneratedAt time.Time           `json:"generatedAt"`
}

// buildPublic assembles the public view of page {id} (no tenant check: callers scope it).
func (m *Module) buildPublic(ctx context.Context, id string) (publicPageJSON, error) {
	out := publicPageJSON{Groups: []publicGroup{}, Maintenance: []publicMaintenance{}, GeneratedAt: time.Now()}
	var showCert, subscribe bool
	var slug, domain string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT title, description, logo_url, footer, show_cert_expiry, subscriptions, slug, coalesce(domain, ''), access <> 'public'
		FROM uptime.status_pages WHERE id = $1`, id).Scan(&out.Title, &out.Description, &out.LogoURL, &out.Footer, &showCert, &subscribe, &slug, &domain, &out.Private); err != nil {
		return out, fmt.Errorf("load page: %w", err)
	}
	out.Subscribe = subscribe && m.mailOn() && m.pageURL(slug, domain) != ""
	rows, _ := m.deps.Pool.Query(ctx, `SELECT s.monitor_id::text, s.display_name, s.group_name,
			CASE WHEN m.paused THEN 'paused' WHEN `+inMaintenance+` THEN 'maintenance' ELSE m.status END, m.tls_expires_at, `+selfAndGroups+`::text[]
		FROM uptime.status_page_monitors s JOIN uptime.monitors m ON m.id = s.monitor_id WHERE s.page_id = $1 ORDER BY s.position`, id)
	type row struct {
		id, name, group, status string
		expires                 *time.Time
		scope                   []string // itself and the groups above it, as maintenance windows name them
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.id, &x.name, &x.group, &x.status, &x.expires, &x.scope)
	})
	if err != nil {
		return out, fmt.Errorf("page monitors: %w", err)
	}
	ids := make([]string, len(list))
	var scopes []string
	for i, x := range list {
		ids[i] = x.id
		scopes = append(scopes, x.scope...)
	}
	days, err := m.days(ctx, ids, 90)
	if err != nil {
		return out, err
	}
	var down, degraded, maint int
	for _, x := range list {
		pm := publicMonitor{Name: x.name, Status: x.status, Days: make([]publicDay, 0, 90)}
		if showCert && x.expires != nil {
			d := int(time.Until(*x.expires).Hours() / 24)
			pm.CertDays = &d
		}
		var good, all int
		for _, d := range days[x.id] {
			pm.Days = append(pm.Days, publicDay{Day: d.Day, Uptime: d.Uptime})
			good, all = good+d.Up+d.Degraded, all+d.Up+d.Down+d.Degraded
		}
		pm.Uptime90 = pct(good, all)
		switch x.status {
		case "down":
			down++
		case "degraded":
			degraded++
		case "maintenance":
			maint++
		}
		if n := len(out.Groups); n == 0 || out.Groups[n-1].Name != x.group {
			out.Groups = append(out.Groups, publicGroup{Name: x.group})
		}
		g := &out.Groups[len(out.Groups)-1]
		g.Monitors = append(g.Monitors, pm)
	}
	out.Status = overallStatus(down, degraded, maint, len(list))
	if out.Posts, err = m.posts(ctx, id, maxPagePosts, " AND (p.resolved_at IS NULL OR p.resolved_at > now() - interval '14 days')"); err != nil {
		return out, err
	}
	if len(ids) > 0 {
		rows, _ = m.deps.Pool.Query(ctx, `SELECT w.title, w.occ_start, CASE WHEN w.occ_end < '9999-01-01' THEN w.occ_end END, w.monitor_ids::text[] FROM uptime.maintenance_windows w
			WHERE w.project_id = (SELECT project_id FROM uptime.status_pages WHERE id = $1) AND w.occ_end > now()
				AND w.occ_start < now() + interval '14 days' AND (cardinality(w.monitor_ids) = 0 OR w.monitor_ids && $2::uuid[])
			ORDER BY w.occ_start LIMIT 20`, id, scopes)
		for rows.Next() {
			var pm publicMaintenance
			var mids []string
			if err := rows.Scan(&pm.Title, &pm.StartsAt, &pm.EndsAt, &mids); err != nil {
				rows.Close()
				return out, fmt.Errorf("scan maintenance: %w", err)
			}
			pm.Monitors = []string{}
			for _, x := range list {
				if len(mids) == 0 || slices.ContainsFunc(x.scope, func(id string) bool { return slices.Contains(mids, id) }) {
					pm.Monitors = append(pm.Monitors, x.name)
				}
			}
			out.Maintenance = append(out.Maintenance, pm)
		}
		if err := rows.Err(); err != nil {
			return out, fmt.Errorf("maintenance: %w", err)
		}
	}
	return out, nil
}

func (m *Module) previewPage(w http.ResponseWriter, r *http.Request) error {
	p, err := m.loadPage(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	out, err := m.buildPublic(r.Context(), p.ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (m *Module) publicPage(w http.ResponseWriter, r *http.Request) error {
	v, err := m.visiblePage(w, r)
	if err != nil {
		return err
	}
	out, err := m.buildPublic(r.Context(), v.id)
	if err != nil {
		return err
	}
	v.cache(w, 30)
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

// overallStatus is a page's status from its monitors' statuses.
func overallStatus(down, degraded, maint, total int) string {
	switch {
	case down > 0 && down == total:
		return "major_outage"
	case down > 0:
		return "partial_outage"
	case degraded > 0:
		return "degraded"
	case maint > 0:
		return "maintenance"
	default:
		return "operational"
	}
}
