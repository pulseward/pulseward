// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Comments on issues (GlitchTip's issue comments).
//
//	GET    /issues/{issue}/comments            -> {comments: Comment[]} (oldest first, at most 500)  errors.overview.view
//	POST   /issues/{issue}/comments {body}     -> 201 {comment}                                     errors.issues.manage
//	PATCH  /issues/{issue}/comments/{id} {body} -> {comment}          own comments only            errors.issues.manage
//	DELETE /issues/{issue}/comments/{id}       -> 204                 own, or with errors.settings.manage
//
// Deleting someone else's comment is audited (errors.comment.deleted); writing comments is not.

const maxCommentRunes = 10000

type Comment struct {
	ID        string         `json:"id"`
	Author    *kernel.Person `json:"author"` // null when the user was deleted
	Body      string         `json:"body"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
	Mine      bool           `json:"mine"`
}

var errCommentNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Comment not found.")

func (m *Module) registerComments(r *kernel.Router) {
	r.OrgWide("GET", "/issues/{issue}/comments", "errors.overview.view", inIssue(m.listComments))
	r.OrgWide("POST", "/issues/{issue}/comments", "errors.issues.manage", inIssue(m.addComment))
	r.OrgWide("PATCH", "/issues/{issue}/comments/{id}", "errors.issues.manage", inIssue(m.editComment))
	r.OrgWide("DELETE", "/issues/{issue}/comments/{id}", "errors.issues.manage", inIssue(m.deleteComment))
}

func commentBody(w http.ResponseWriter, r *http.Request) (string, error) {
	var in struct {
		Body string `json:"body"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return "", err
	}
	body := strings.TrimSpace(in.Body)
	if body == "" {
		return "", kernel.Invalid(map[string]string{"body": "is required"})
	}
	if utf8.RuneCountInString(body) > maxCommentRunes {
		return "", kernel.Invalid(map[string]string{"body": fmt.Sprintf("must be at most %d characters", maxCommentRunes)})
	}
	return body, nil
}

// comments loads comments of the issue's project matching cond (on c), with their authors.
func (m *Module) comments(r *http.Request, cond string, a args) ([]Comment, error) {
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	sql := `SELECT c.id::text, COALESCE(c.user_id::text, ''), c.body, c.created_at, c.updated_at FROM errors.issue_comments c
		WHERE c.project_id = ` + a.add(project(ctx).ID) + " AND " + cond + " ORDER BY c.created_at, c.id LIMIT 500"
	rows, _ := m.deps.Pool.Query(ctx, sql, a...)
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
	people, err := m.people(ctx, project(ctx), authors)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Author != nil {
			p := people[out[i].Author.ID]
			out[i].Author = &p
		}
	}
	return out, nil
}

func (m *Module) listComments(w http.ResponseWriter, r *http.Request) error {
	id, err := m.issueID(r)
	if err != nil {
		return err
	}
	var a args
	list, err := m.comments(r, "c.issue_id = "+a.add(id), a)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"comments": list})
	return nil
}

// oneComment answers with comment id of the current project.
func (m *Module) oneComment(w http.ResponseWriter, r *http.Request, status int, id string) error {
	var a args
	list, err := m.comments(r, "c.id = "+a.add(id)+"::uuid", a)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errCommentNotFound
	}
	kernel.WriteJSON(w, status, map[string]any{"comment": list[0]})
	return nil
}

func (m *Module) addComment(w http.ResponseWriter, r *http.Request) error {
	issueID, err := m.issueID(r)
	if err != nil {
		return err
	}
	body, err := commentBody(w, r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	var id string
	if err := m.deps.Pool.QueryRow(ctx, `INSERT INTO errors.issue_comments (issue_id, project_id, user_id, body)
		VALUES ($1, $2, $3, $4) RETURNING id::text`, issueID, project(ctx).ID, pr.UserID, body).Scan(&id); err != nil {
		return fmt.Errorf("insert comment: %w", err)
	}
	m.notifyComment(ctx, issueID, body)
	return m.oneComment(w, r, http.StatusCreated, id)
}

// commentID returns {id} if it is a comment of issue {number} in project(ctx).
func (m *Module) commentID(r *http.Request) (id, author string, err error) {
	issueID, err := m.issueID(r)
	if err != nil {
		return "", "", err
	}
	id = r.PathValue("id")
	if !uuidExactRe.MatchString(id) {
		return "", "", errCommentNotFound
	}
	err = m.deps.Pool.QueryRow(r.Context(), `SELECT COALESCE(user_id::text, '') FROM errors.issue_comments
		WHERE id = $1 AND issue_id = $2 AND project_id = $3`, id, issueID, project(r.Context()).ID).Scan(&author)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return "", "", errCommentNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("find comment: %w", err)
	}
	return id, author, nil
}

func (m *Module) editComment(w http.ResponseWriter, r *http.Request) error {
	id, author, err := m.commentID(r)
	if err != nil {
		return err
	}
	pr, _ := kernel.PrincipalFrom(r.Context())
	if author != pr.UserID {
		return errCommentNotFound // only the author edits; others cannot tell it from a missing comment
	}
	body, err := commentBody(w, r)
	if err != nil {
		return err
	}
	if _, err := m.deps.Pool.Exec(r.Context(), `UPDATE errors.issue_comments SET body = $2, updated_at = now() WHERE id = $1`, id, body); err != nil {
		return fmt.Errorf("update comment: %w", err)
	}
	return m.oneComment(w, r, http.StatusOK, id)
}

func (m *Module) deleteComment(w http.ResponseWriter, r *http.Request) error {
	id, author, err := m.commentID(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	p := project(ctx)
	moderated := author != pr.UserID
	if moderated {
		ok := false
		if m.tenancy != nil {
			if ok, err = m.tenancy.Can(ctx, pr, "errors.settings.manage", kernel.OrgFrom(ctx), &p); err != nil {
				return fmt.Errorf("check permission: %w", err)
			}
		}
		if !ok {
			return errCommentNotFound
		}
	}
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM errors.issue_comments WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete comment: %w", err)
	}
	if moderated {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.comment.deleted", OrgID: p.OrgID, ProjectID: p.ID,
			TargetType: "comment", TargetID: id, Meta: map[string]any{"author": author}})
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
