package errors

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Merge issues (GlitchTip and Sentry "Merge"): the issue with the most events (ties: the lowest
// number) absorbs the others. Their events, environments, affected users and comments move to it,
// their fingerprints become aliases so new events keep arriving there, and they are deleted.
// Status, assignee and number are the primary's. There is no unmerge.
//
//	POST /issues/merge {issues: [2..100 short IDs of one project]} -> {issue: Issue}  errors.issues.manage
//	     audit errors.issue.merged (target: the primary, meta: merged numbers)

func (m *Module) registerMerge(r *kernel.Router) {
	r.OrgWide("POST", "/issues/merge", "errors.issues.manage", m.mergeIssues)
}

func (m *Module) mergeIssues(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Issues []string `json:"issues"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Issues) < 2 || len(in.Issues) > maxBulk {
		return kernel.Invalid(map[string]string{"issues": fmt.Sprintf("must list 2 to %d issues", maxBulk)})
	}
	ctx := r.Context()
	byProject := resolveShortIDs(ctx, in.Issues)
	if len(byProject) > 1 {
		return kernel.Invalid(map[string]string{"issues": "must all be issues of one project"})
	}
	var p kernel.Project
	var numbers []int64
	for p, numbers = range byProject {
	}
	var primary string
	var primaryNumber int64
	var merged []int64
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var err error
		primary, primaryNumber, merged, err = merge(ctx, tx, p.ID, numbers)
		return err
	})
	if err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.issue.merged", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "issue", TargetID: primary, Meta: map[string]any{"number": primaryNumber, "merged": merged}})
	var a args
	list, err := m.issues(ctx, issueSQL(&a, "", false)+" WHERE i.id = "+a.add(primary), a)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"issue": list[0]})
	return nil
}

// merge merges the project's issues with the given numbers inside tx and returns the primary.
func merge(ctx context.Context, tx pgx.Tx, projectID string, numbers []int64) (primary string, primaryNumber int64, merged []int64, err error) {
	rows, _ := tx.Query(ctx, `SELECT id::text, number FROM errors.issues WHERE project_id = $1 AND number = ANY($2)
		ORDER BY event_count DESC, number FOR UPDATE`, projectID, numbers)
	var ids []string
	var id string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error {
		ids = append(ids, id)
		merged = append(merged, n)
		return nil
	}); err != nil {
		return "", 0, nil, fmt.Errorf("lock issues: %w", err)
	}
	if len(ids) < 2 {
		return "", 0, nil, kernel.Invalid(map[string]string{"issues": "must name at least 2 issues of one project"})
	}
	primary, primaryNumber, others := ids[0], merged[0], ids[1:]
	merged = merged[1:]
	for _, q := range []string{
		`UPDATE errors.events SET issue_id = $1 WHERE project_id = $3 AND issue_id = ANY($2::uuid[])`,
		`INSERT INTO errors.issue_environments AS x (issue_id, environment, first_seen, last_seen, event_count)
			SELECT $1, environment, min(first_seen), max(last_seen), sum(event_count) FROM errors.issue_environments
			WHERE issue_id = ANY($2::uuid[]) OR issue_id = $1 GROUP BY environment
			ON CONFLICT (issue_id, environment) DO UPDATE SET first_seen = EXCLUDED.first_seen, last_seen = EXCLUDED.last_seen,
				event_count = EXCLUDED.event_count`,
		`INSERT INTO errors.issue_users (issue_id, user_key) SELECT $1, user_key FROM errors.issue_users
			WHERE issue_id = ANY($2::uuid[]) ON CONFLICT DO NOTHING`,
		`UPDATE errors.issue_comments SET issue_id = $1 WHERE issue_id = ANY($2::uuid[])`,
		`UPDATE errors.issue_activity SET issue_id = $1 WHERE issue_id = ANY($2::uuid[])`,
		`UPDATE errors.issue_aliases SET issue_id = $1 WHERE issue_id = ANY($2::uuid[])`,
		`INSERT INTO errors.issue_aliases (project_id, fingerprint, issue_id) SELECT project_id, fingerprint, $1 FROM errors.issues
			WHERE id = ANY($2::uuid[]) ON CONFLICT (project_id, fingerprint) DO UPDATE SET issue_id = $1`,
		`UPDATE errors.issues i SET event_count = a.n, first_seen = a.f, last_seen = a.l,
				user_count = (SELECT count(*) FROM errors.issue_users WHERE issue_id = $1),
				first_release = COALESCE((SELECT first_release FROM errors.issues WHERE (id = $1 OR id = ANY($2::uuid[])) AND first_release <> ''
					ORDER BY first_seen LIMIT 1), ''),
				last_release = COALESCE((SELECT last_release FROM errors.issues WHERE (id = $1 OR id = ANY($2::uuid[])) AND last_release <> ''
					ORDER BY last_seen DESC LIMIT 1), '')
			FROM (SELECT sum(event_count) AS n, min(first_seen) AS f, max(last_seen) AS l FROM errors.issues
				WHERE id = $1 OR id = ANY($2::uuid[])) a
			WHERE i.id = $1`,
		`DELETE FROM errors.issues WHERE project_id = $3 AND id = ANY($2::uuid[]) AND id <> $1`,
	} {
		a := []any{primary, others}
		if strings.Contains(q, "$3") {
			a = append(a, projectID)
		}
		if _, err := tx.Exec(ctx, q, a...); err != nil {
			return "", 0, nil, fmt.Errorf("merge issues: %w", err)
		}
	}
	return primary, primaryNumber, merged, nil
}
