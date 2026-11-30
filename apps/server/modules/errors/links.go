// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// External links of an issue: tickets in Jira, Linear, GitHub and the like (Issue.links). Triage,
// so not audited; each change is an activity entry (link_added, link_removed with {url, title}).
//
//	POST   /issues/{issue}/links {url, title?} -> 201 {link}   errors.issues.manage
//	DELETE /issues/{issue}/links/{id}          -> 204          errors.issues.manage

const maxIssueLinks = 20

// IssueLink is an external link of an issue (types.ts mirrors it).
type IssueLink struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
}

var errLinkNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Link not found.")

func (m *Module) registerLinks(r *kernel.Router) {
	r.OrgWide("POST", "/issues/{issue}/links", "errors.issues.manage", inIssue(m.addLink))
	r.OrgWide("DELETE", "/issues/{issue}/links/{id}", "errors.issues.manage", inIssue(m.deleteLink))
}

// issueLinks loads the links of the given issues, oldest first per issue.
func (m *Module) issueLinks(ctx context.Context, ids []string) (map[string][]IssueLink, error) {
	out := map[string][]IssueLink{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT issue_id::text, id::text, url, title, created_at FROM errors.issue_links
		WHERE issue_id = ANY($1::uuid[]) ORDER BY created_at, id`, ids)
	var issue string
	var l IssueLink
	if _, err := pgx.ForEachRow(rows, []any{&issue, &l.ID, &l.URL, &l.Title, &l.CreatedAt}, func() error {
		out[issue] = append(out[issue], l)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("query issue links: %w", err)
	}
	return out, nil
}

func (m *Module) addLink(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	in.URL, in.Title = strings.TrimSpace(in.URL), strings.TrimSpace(in.Title)
	bad := map[string]string{}
	u, err := url.Parse(in.URL)
	switch {
	case in.URL == "":
		bad["url"] = "is required"
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(in.URL) > 2000:
		bad["url"] = "must be an http or https address of at most 2000 characters, e.g. https://linear.app/acme/issue/ENG-42"
	}
	if utf8.RuneCountInString(in.Title) > 200 || strings.ContainsFunc(in.Title, unicode.IsControl) {
		bad["title"] = "must be one line of at most 200 characters"
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	issueID, err := m.issueID(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	var l IssueLink
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO errors.issue_links (issue_id, url, title, created_by)
			SELECT $1, $2, $3, $4 WHERE (SELECT count(*) FROM errors.issue_links WHERE issue_id = $1) < $5
			RETURNING id::text, url, title, created_at`, issueID, in.URL, in.Title, pr.UserID, maxIssueLinks).Scan(&l.ID, &l.URL, &l.Title, &l.CreatedAt)
		if stderrors.Is(err, pgx.ErrNoRows) {
			return kernel.Invalid(map[string]string{"url": fmt.Sprintf("an issue can have at most %d links", maxIssueLinks)})
		}
		if err != nil {
			return fmt.Errorf("add link: %w", err)
		}
		return linkActivity(ctx, tx, issueID, pr.UserID, "link_added", l)
	})
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"link": l})
	return nil
}

func (m *Module) deleteLink(w http.ResponseWriter, r *http.Request) error {
	issueID, err := m.issueID(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var l IssueLink
		err := tx.QueryRow(ctx, `DELETE FROM errors.issue_links WHERE issue_id = $1 AND id::text = $2 RETURNING id::text, url, title, created_at`,
			issueID, r.PathValue("id")).Scan(&l.ID, &l.URL, &l.Title, &l.CreatedAt)
		if stderrors.Is(err, pgx.ErrNoRows) {
			return errLinkNotFound
		}
		if err != nil {
			return fmt.Errorf("delete link: %w", err)
		}
		return linkActivity(ctx, tx, issueID, pr.UserID, "link_removed", l)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func linkActivity(ctx context.Context, tx pgx.Tx, issueID, userID, kind string, l IssueLink) error {
	if _, err := tx.Exec(ctx, `INSERT INTO errors.issue_activity (issue_id, user_id, kind, data) VALUES ($1, $2, $3, jsonb_build_object('url', $4::text, 'title', $5::text))`,
		issueID, userID, kind, l.URL, l.Title); err != nil {
		return fmt.Errorf("link activity: %w", err)
	}
	return nil
}
