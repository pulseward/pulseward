package errors

import (
	"cmp"
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Issue actions: status and assignment, one issue or many (bulk), and bulk delete.
//
//	PATCH  /issues/{number} IssueUpdate          -> {issue: Issue}        errors.issues.manage
//	PATCH  /issues {numbers, ...IssueUpdate}     -> {updated: n}          errors.issues.manage
//	DELETE /issues?numbers=1,2,3                 -> {deleted: n}          errors.settings.manage
//
// IssueUpdate is {status?, assignee?}: assignee is a user ID or "me", "" unassigns, absent keeps it. The
// assignee must be able to see the project (errors.overview.view). A bulk call takes 1 to 100
// issue numbers of the current project; unknown numbers are skipped. Deletes are audited
// (errors.issue.deleted per issue); triage is not.

const maxBulk = 100

type issueUpdate struct {
	Status   *string `json:"status"`
	Assignee *string `json:"assignee"`
}

func (m *Module) registerIssueActions(r *kernel.Router) {
	r.Project("PATCH", "/issues/{number}", "errors.issues.manage", m.updateIssue)
	r.Project("PATCH", "/issues", "errors.issues.manage", m.bulkUpdate)
	r.Project("DELETE", "/issues", "errors.settings.manage", m.bulkDelete)
}

// people returns the users with the given IDs as Persons. Users who can no longer see the project
// come back as Former, without name or avatar.
// ponytail: one permission check per distinct user; a kernel batch check if pages show many people.
func (m *Module) people(ctx context.Context, ids []string) (map[string]Person, error) {
	out := map[string]Person{}
	var visible []string
	for _, id := range ids {
		if _, done := out[id]; done {
			continue
		}
		out[id] = Person{ID: id, Former: true}
		ok, err := m.canSee(ctx, id)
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
			out[id] = Person{ID: id, Name: cmp.Or(u.Name, "Unnamed member"), AvatarURL: u.AvatarURL}
		}
	}
	return out, nil
}

// canSee reports whether user id may see the current project's issues.
func (m *Module) canSee(ctx context.Context, id string) (bool, error) {
	if m.tenancy == nil || !uuidExactRe.MatchString(id) {
		return false, nil
	}
	p := kernel.ProjectFrom(ctx)
	ok, err := m.tenancy.Can(ctx, kernel.Principal{Kind: kernel.PrincipalUser, UserID: id}, "errors.overview.view", kernel.OrgFrom(ctx), &p)
	if err != nil && !stderrors.Is(err, kernel.ErrTwoFactorRequired) {
		return false, fmt.Errorf("check access: %w", err)
	}
	return ok, nil
}

// validate checks u (resolving assignee "me") and adds per-field messages to bad.
func (m *Module) validate(ctx context.Context, u issueUpdate, bad map[string]string) error {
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
	ok, err := m.canSee(ctx, *u.Assignee)
	if err != nil {
		return err
	}
	if !ok {
		bad["assignee"] = "must be a member who can see this project"
	}
	return nil
}

// apply updates the current project's issues with the given numbers and returns how many exist.
// Triage (status, assignee) is not audited, like status changes before it: the issue row records
// who changed the status last.
func (m *Module) apply(ctx context.Context, numbers []int64, u issueUpdate) (int64, error) {
	pr, _ := kernel.PrincipalFrom(ctx)
	// The same status is a no-op: status_changed_* stay.
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE errors.issues SET
			status = COALESCE($3::text, status),
			status_changed_at = CASE WHEN $3::text IS NOT NULL AND status <> $3::text THEN now() ELSE status_changed_at END,
			status_changed_by = CASE WHEN $3::text IS NOT NULL AND status <> $3::text THEN $4::uuid ELSE status_changed_by END,
			assignee_id = CASE WHEN $5::text IS NULL THEN assignee_id ELSE NULLIF($5::text, '')::uuid END
		WHERE project_id = $1 AND number = ANY($2)`,
		kernel.ProjectFrom(ctx).ID, numbers, u.Status, pr.UserID, u.Assignee)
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
	if err := m.validate(r.Context(), u, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if _, err := m.apply(r.Context(), []int64{n}, u); err != nil {
		return err
	}
	iss, err := m.loadIssue(r)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"issue": iss})
	return nil
}

func checkNumbers(numbers []int64, bad map[string]string) {
	if len(numbers) == 0 || len(numbers) > maxBulk {
		bad["numbers"] = fmt.Sprintf("must list 1 to %d issues", maxBulk)
	}
}

func (m *Module) bulkUpdate(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Numbers []int64 `json:"numbers"`
		issueUpdate
	}
	if err := kernel.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	bad := map[string]string{}
	checkNumbers(body.Numbers, bad)
	if err := m.validate(r.Context(), body.issueUpdate, bad); err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	n, err := m.apply(r.Context(), body.Numbers, body.issueUpdate)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"updated": n})
	return nil
}

func (m *Module) bulkDelete(w http.ResponseWriter, r *http.Request) error {
	var numbers []int64
	bad := map[string]string{}
	for s := range strings.SplitSeq(r.URL.Query().Get("numbers"), ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil || n < 1 {
			bad["numbers"] = "must be issue numbers separated by commas"
			break
		}
		numbers = append(numbers, n)
	}
	if len(bad) == 0 {
		checkNumbers(numbers, bad)
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	// ponytail: one statement cascades all events of up to 100 issues; batch if huge issues make it slow.
	rows, _ := m.deps.Pool.Query(ctx, `DELETE FROM errors.issues WHERE project_id = $1 AND number = ANY($2) RETURNING id::text, number, title`,
		p.ID, numbers)
	var deleted []kernel.AuditEvent
	var id, title string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &n, &title}, func() error {
		deleted = append(deleted, kernel.AuditEvent{Action: "errors.issue.deleted", OrgID: p.OrgID, ProjectID: p.ID,
			TargetType: "issue", TargetID: id, Meta: map[string]any{"number": n, "title": title}})
		return nil
	}); err != nil {
		return fmt.Errorf("delete issues: %w", err)
	}
	for _, d := range deleted {
		m.deps.Audit.Record(ctx, d)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deleted": len(deleted)})
	return nil
}
