// SPDX-License-Identifier: AGPL-3.0-only

// Package comments serves comments on a module's entities (Errors issues, Security findings, Uptime
// incidents) with one set of rules. Each module keeps its own table in its schema:
//
//	id uuid PK, <parent> uuid NOT NULL (the entity, ON DELETE CASCADE), project_id uuid NOT NULL,
//	user_id uuid (ON DELETE SET NULL), body text NOT NULL, created_at, updated_at
//
// and mounts the handlers on its own routes ({comment} = the comment ID):
//
//	GET    .../comments                  -> {comments: Comment[]} (oldest first, at most 500)   view permission
//	POST   .../comments {body}           -> 201 {comment}                                        write permission
//	PATCH  .../comments/{comment} {body} -> {comment}          own comments only                write permission
//	DELETE .../comments/{comment}        -> 204                own, or with Moderate             write permission
//
// Bodies are Markdown, rendered by the web without raw HTML. Writing comments is triage and not
// audited; deleting someone else's comment is (Audit).
package comments

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// MaxRunes caps a comment's body.
const MaxRunes = 10000

type Comment struct {
	ID        string         `json:"id"`
	Author    *kernel.Person `json:"author"` // null when the user was deleted
	Body      string         `json:"body"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
	Mine      bool           `json:"mine"`
}

var ErrNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Comment not found.")

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type Handlers struct {
	Pool     *pgxpool.Pool
	Auditor  kernel.Auditor
	Table    string // schema-qualified, e.g. "security.finding_comments"
	Parent   string // the entity column, e.g. "finding_id"
	View     string // permission an author needs in the project to be shown by name (else Former)
	Moderate string // permission to delete other users' comments
	Audit    string // audit action of such a delete, e.g. "security.comment.deleted"
	// Resolve returns the request's entity ID and its project, or a 404 error when it is not visible.
	Resolve func(r *http.Request) (kernel.Project, string, error)
	// Core returns the user directory and tenancy (wired after New); either may be nil in tests.
	Core func() (kernel.Directory, kernel.Tenancy)
	// Added runs after a new comment was stored (personal notifications); may be nil.
	Added func(ctx context.Context, p kernel.Project, parent, body string)
}

func body(w http.ResponseWriter, r *http.Request) (string, error) {
	var in struct {
		Body string `json:"body"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return "", err
	}
	b := strings.TrimSpace(in.Body)
	if b == "" {
		return "", kernel.Invalid(map[string]string{"body": "is required"})
	}
	if utf8.RuneCountInString(b) > MaxRunes {
		return "", kernel.Invalid(map[string]string{"body": fmt.Sprintf("must be at most %d characters", MaxRunes)})
	}
	return b, nil
}

// load returns the comments of parent in p, all of them or only id.
func (h *Handlers) load(ctx context.Context, p kernel.Project, parent, id string) ([]Comment, error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	q := `SELECT id::text, COALESCE(user_id::text, ''), body, created_at, updated_at FROM ` + h.Table +
		` WHERE project_id = $1 AND ` + h.Parent + ` = $2 AND ($3 = '' OR id = NULLIF($3, '')::uuid) ORDER BY created_at, id LIMIT 500`
	rows, _ := h.Pool.Query(ctx, q, p.ID, parent, id)
	out := []Comment{}
	var authors []string
	var c Comment
	var author string
	if _, err := pgx.ForEachRow(rows, []any{&c.ID, &author, &c.Body, &c.CreatedAt, &c.UpdatedAt}, func() error {
		c.Mine, c.Author = author != "" && author == pr.UserID, nil
		if author != "" {
			c.Author = &kernel.Person{ID: author}
			authors = append(authors, author)
		}
		out = append(out, c)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("query comments: %w", err)
	}
	people, err := h.people(ctx, p, authors)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Author != nil {
			person := people[out[i].Author.ID]
			out[i].Author = &person
		}
	}
	return out, nil
}

// people returns the authors as Persons; those who can no longer see p come back Former, without name.
// ponytail: one permission check per distinct author; a kernel batch check if threads get long.
func (h *Handlers) people(ctx context.Context, p kernel.Project, ids []string) (map[string]kernel.Person, error) {
	dir, ten := h.Core()
	org := kernel.OrgFrom(ctx)
	out := map[string]kernel.Person{}
	var visible []string
	for _, id := range ids {
		if _, done := out[id]; done {
			continue
		}
		out[id] = kernel.Person{ID: id, Former: true}
		if ten == nil {
			continue
		}
		ok, err := ten.Can(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, h.View, org, &p)
		if err != nil && !errors.Is(err, kernel.ErrTwoFactorRequired) {
			return nil, fmt.Errorf("check access: %w", err)
		}
		if ok {
			visible = append(visible, id)
		}
	}
	if len(visible) == 0 || dir == nil {
		return out, nil
	}
	users, err := dir.Users(ctx, visible)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	for _, id := range visible {
		if u, ok := users[id]; ok {
			out[id] = kernel.Person{ID: id, Name: cmp.Or(u.Name, "Unnamed member"), AvatarURL: u.AvatarURL}
		}
	}
	return out, nil
}

func (h *Handlers) one(ctx context.Context, w http.ResponseWriter, p kernel.Project, parent, id string, status int) error {
	list, err := h.load(ctx, p, parent, id)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return ErrNotFound
	}
	kernel.WriteJSON(w, status, map[string]any{"comment": list[0]})
	return nil
}

func (h *Handlers) List(w http.ResponseWriter, r *http.Request) error {
	p, parent, err := h.Resolve(r)
	if err != nil {
		return err
	}
	list, err := h.load(r.Context(), p, parent, "")
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"comments": list})
	return nil
}

func (h *Handlers) Add(w http.ResponseWriter, r *http.Request) error {
	p, parent, err := h.Resolve(r)
	if err != nil {
		return err
	}
	b, err := body(w, r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	var id string
	if err := h.Pool.QueryRow(ctx, `INSERT INTO `+h.Table+` (`+h.Parent+`, project_id, user_id, body) VALUES ($1, $2, $3, $4) RETURNING id::text`,
		parent, p.ID, pr.UserID, b).Scan(&id); err != nil {
		return fmt.Errorf("insert comment: %w", err)
	}
	if h.Added != nil {
		h.Added(ctx, p, parent, b)
	}
	return h.one(ctx, w, p, parent, id, http.StatusCreated)
}

// find returns the request's comment ({comment} of the entity) and its author ("" when deleted).
func (h *Handlers) find(r *http.Request) (p kernel.Project, parent, id, author string, err error) {
	if p, parent, err = h.Resolve(r); err != nil {
		return
	}
	id = r.PathValue("comment")
	if !uuidRe.MatchString(id) {
		err = ErrNotFound
		return
	}
	err = h.Pool.QueryRow(r.Context(), `SELECT COALESCE(user_id::text, '') FROM `+h.Table+` WHERE id = $1 AND `+h.Parent+` = $2 AND project_id = $3`,
		id, parent, p.ID).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	} else if err != nil {
		err = fmt.Errorf("find comment: %w", err)
	}
	return
}

func (h *Handlers) Edit(w http.ResponseWriter, r *http.Request) error {
	p, parent, id, author, err := h.find(r)
	if err != nil {
		return err
	}
	if pr, _ := kernel.PrincipalFrom(r.Context()); author != pr.UserID {
		return ErrNotFound // only the author edits; others cannot tell it from a missing comment
	}
	b, err := body(w, r)
	if err != nil {
		return err
	}
	if _, err := h.Pool.Exec(r.Context(), `UPDATE `+h.Table+` SET body = $2, updated_at = now() WHERE id = $1`, id, b); err != nil {
		return fmt.Errorf("update comment: %w", err)
	}
	return h.one(r.Context(), w, p, parent, id, http.StatusOK)
}

func (h *Handlers) Delete(w http.ResponseWriter, r *http.Request) error {
	p, _, id, author, err := h.find(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	moderated := author != pr.UserID
	if moderated {
		ok := false
		if _, ten := h.Core(); ten != nil {
			if ok, err = ten.Can(ctx, pr, h.Moderate, kernel.OrgFrom(ctx), &p); err != nil {
				return fmt.Errorf("check permission: %w", err)
			}
		}
		if !ok {
			return ErrNotFound
		}
	}
	if _, err := h.Pool.Exec(ctx, `DELETE FROM `+h.Table+` WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete comment: %w", err)
	}
	if moderated {
		h.Auditor.Record(ctx, kernel.AuditEvent{Action: h.Audit, OrgID: p.OrgID, ProjectID: p.ID,
			TargetType: "comment", TargetID: id, Meta: map[string]any{"author": author}})
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
