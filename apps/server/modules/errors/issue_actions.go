package errors

import (
	"cmp"
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Issue actions: status and assignment, one issue or many (bulk), and bulk delete.
//
//	PATCH  /issues/{issue} IssueUpdate           -> {issue: Issue}        errors.issues.manage
//	PATCH  /issues {issues, ...IssueUpdate}      -> {updated: n}          errors.issues.manage
//	DELETE /issues?issues=WEB-1,API-2            -> {deleted: n}          errors.settings.manage
//
// IssueUpdate is {status?, assignee?}: assignee is a user ID or "me", "" unassigns, absent keeps it. The
// assignee must be able to see the issue's project (errors.overview.view). A bulk call takes 1 to
// 100 short IDs, possibly of several projects; unknown ones and those in projects where the user
// lacks the route's permission are skipped. Deletes are audited (errors.issue.deleted per issue);
// triage is not.

const maxBulk = 100

type issueUpdate struct {
	Status   *string `json:"status"`
	Assignee *string `json:"assignee"`
}

func (m *Module) registerIssueActions(r *kernel.Router) {
	r.OrgWide("PATCH", "/issues/{issue}", "errors.issues.manage", inIssue(m.updateIssue))
	r.OrgWide("PATCH", "/issues", "errors.issues.manage", m.bulkUpdate)
	r.OrgWide("DELETE", "/issues", "errors.settings.manage", m.bulkDelete)
}

// people returns the users with the given IDs as Persons. Users who can no longer see project p
// come back as Former, without name or avatar.
// ponytail: one permission check per distinct user; a kernel batch check if pages show many people.
func (m *Module) people(ctx context.Context, p kernel.Project, ids []string) (map[string]kernel.Person, error) {
	out := map[string]kernel.Person{}
	var visible []string
	for _, id := range ids {
		if _, done := out[id]; done {
			continue
		}
		out[id] = kernel.Person{ID: id, Former: true}
		ok, err := m.canSee(ctx, p, id)
		if err != nil {
			return nil, err
		}
		if ok {
			visible = append(visible, id)
		}
	}
	if len(visible) == 0 || m.dir == nil {
		return out, nil
	}
	users, err := m.dir.Users(ctx, visible)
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

// canSee reports whether user id may see project p's issues.
func (m *Module) canSee(ctx context.Context, p kernel.Project, id string) (bool, error) {
	return m.canSeeIn(ctx, kernel.OrgFrom(ctx), p, id)
}

// canSeeIn is canSee outside a request (background alerts).
func (m *Module) canSeeIn(ctx context.Context, org kernel.Org, p kernel.Project, id string) (bool, error) {
	if m.tenancy == nil || !uuidExactRe.MatchString(id) {
		return false, nil
	}
	ok, err := m.tenancy.Can(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, "errors.overview.view", org, &p)
	if err != nil && !stderrors.Is(err, kernel.ErrTwoFactorRequired) {
		return false, fmt.Errorf("check access: %w", err)
	}
	return ok, nil
}

// validate checks u for issues of project p (resolving assignee "me") and adds per-field messages to bad.
func (m *Module) validate(ctx context.Context, p kernel.Project, u issueUpdate, bad map[string]string) error {
	if u.Status == nil && u.Assignee == nil {
		bad["status"] = "set status or assignee"
	}
	if u.Status != nil && !slices.Contains(statuses, *u.Status) {
		bad["status"] = "must be unresolved, resolved or ignored"
	}
	if u.Assignee == nil || *u.Assignee == "" {
		return nil
	}
	if *u.Assignee == "me" {
		pr, _ := kernel.PrincipalFrom(ctx)
		*u.Assignee = pr.UserID
	}
	ok, err := m.canSee(ctx, p, *u.Assignee)
	if err != nil {
		return err
	}
	if !ok {
		bad["assignee"] = "must be a member who can see the project " + p.Slug
	}
	return nil
}

// apply updates project p's issues with the given numbers and returns how many exist.
// Triage (status, assignee) is not audited, like status changes before it: the issue row records
// who changed the status last.
func (m *Module) apply(ctx context.Context, p kernel.Project, numbers []int64, u issueUpdate) (int64, error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	// The same status is a no-op: status_changed_* stay.
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE errors.issues SET
			status = COALESCE($3::text, status),
			status_changed_at = CASE WHEN $3::text IS NOT NULL AND status <> $3::text THEN now() ELSE status_changed_at END,
			status_changed_by = CASE WHEN $3::text IS NOT NULL AND status <> $3::text THEN $4::uuid ELSE status_changed_by END,
			assignee_id = CASE WHEN $5::text IS NULL THEN assignee_id ELSE NULLIF($5::text, '')::uuid END
		WHERE project_id = $1 AND number = ANY($2)`,
		p.ID, numbers, u.Status, pr.UserID, u.Assignee)
	if err != nil {
		return 0, fmt.Errorf("update issues: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (m *Module) updateIssue(w http.ResponseWriter, r *http.Request) error {
	n, ok := issueNumber(r)
	if !ok {
		return errIssueNotFound
	}
	var u issueUpdate
	if err := kernel.DecodeJSON(w, r, &u); err != nil {
		return err
	}
	bad := map[string]string{}
	p := project(r.Context())
	if err := m.validate(r.Context(), p, u, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if _, err := m.apply(r.Context(), p, []int64{n}, u); err != nil {
		return err
	}
	iss, err := m.loadIssue(r)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"issue": iss})
	return nil
}

func checkIssues(ids []string, bad map[string]string) {
	if len(ids) == 0 || len(ids) > maxBulk {
		bad["issues"] = fmt.Sprintf("must list 1 to %d issues", maxBulk)
	}
}

func (m *Module) bulkUpdate(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Issues []string `json:"issues"`
		issueUpdate
	}
	if err := kernel.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	ctx := r.Context()
	bad := map[string]string{}
	checkIssues(body.Issues, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	byProject := resolveShortIDs(ctx, body.Issues)
	if len(byProject) == 0 && body.Status != nil { // nothing to update, still answer a bad status
		if err := m.validate(ctx, kernel.Project{}, issueUpdate{Status: body.Status}, bad); err != nil {
			return err
		}
	}
	for p := range byProject { // resolves assignee "me" in place
		if err := m.validate(ctx, p, body.issueUpdate, bad); err != nil {
			return err
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var n int64
	for p, numbers := range byProject {
		c, err := m.apply(ctx, p, numbers, body.issueUpdate)
		if err != nil {
			return err
		}
		n += c
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"updated": n})
	return nil
}

func (m *Module) bulkDelete(w http.ResponseWriter, r *http.Request) error {
	var ids []string
	if q := r.URL.Query().Get("issues"); q != "" {
		ids = strings.Split(q, ",")
	}
	bad := map[string]string{}
	checkIssues(ids, bad)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	var deleted []kernel.AuditEvent
	for p, numbers := range resolveShortIDs(ctx, ids) {
		// ponytail: one statement cascades all events of up to 100 issues; batch if huge issues make it slow.
		rows, _ := m.deps.Pool.Query(ctx, `DELETE FROM errors.issues WHERE project_id = $1 AND number = ANY($2) RETURNING id::text, number, title`,
			p.ID, numbers)
		var id, title string
		var n int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &n, &title}, func() error {
			deleted = append(deleted, kernel.AuditEvent{Action: "errors.issue.deleted", OrgID: p.OrgID, ProjectID: p.ID,
				TargetType: "issue", TargetID: id, Meta: map[string]any{"number": n, "title": title}})
			return nil
		}); err != nil {
			return fmt.Errorf("delete issues: %w", err)
		}
	}
	for _, d := range deleted {
		m.deps.Audit.Record(ctx, d)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deleted": len(deleted)})
	return nil
}
