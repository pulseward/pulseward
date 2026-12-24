// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Merge issues (GlitchTip and Sentry "Merge"): the issue with the most events (ties: the lowest
// number) absorbs the others. Their events, environments, affected users and comments move to it,
// their fingerprints become aliases so new events keep arriving there, and they are deleted.
// Status, assignee and number are the primary's.
//
// Unmerge (GlitchTip's "Merged" tab) splits alias fingerprints off again into one new unresolved
// issue with a new number: the events that arrived with them (events.fingerprint, migration 0016)
// and their environments and affected users move along. The issue keeps its own fingerprint, the
// rest stays with it: comments, activity, events counted but not stored (hourly cap) and events
// merged before migration 0016 (fingerprint NULL, shown as "unattributed"). Its affected users are
// not reduced (the count is "since first seen" and not every user's events are still stored).
// A fingerprint without stored events cannot be split off.
//
//	POST /issues/merge {issues: [2..100 short IDs of one project]} -> {issue: Issue}  errors.issues.manage
//	     audit errors.issue.merged (target: the primary, meta: merged numbers)
//	GET  /issues/{issue}/fingerprints -> {fingerprints: [Fingerprint], unattributed}  errors.overview.view
//	POST /issues/{issue}/unmerge {fingerprints: [hex alias fingerprints]} -> {issue: Issue (the new one)}  errors.issues.manage
//	     audit errors.issue.unmerged (target: the issue, meta: number, newIssue (number), fingerprints (count))

func (m *Module) registerMerge(r *kernel.Router) {
	r.OrgWide("POST", "/issues/merge", "errors.issues.manage", m.mergeIssues)
	r.OrgWide("GET", "/issues/{issue}/fingerprints", "errors.overview.view", inIssue(m.listFingerprints))
	r.OrgWide("POST", "/issues/{issue}/unmerge", "errors.issues.manage", inIssue(m.unmergeIssue))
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
		// The merged issue keeps maxIssueLinks links, one per URL: its own first (it has at most that
		// many), then the newest of the others.
		`DELETE FROM errors.issue_links WHERE issue_id = ANY($2::uuid[]) AND id NOT IN (
			SELECT id FROM (SELECT DISTINCT ON (url) id, issue_id, created_at FROM errors.issue_links
				WHERE issue_id = $1 OR issue_id = ANY($2::uuid[]) ORDER BY url, issue_id = $1 DESC, created_at DESC, id DESC) d
			ORDER BY issue_id = $1 DESC, created_at DESC, id DESC LIMIT ` + strconv.Itoa(maxIssueLinks) + `)`,
		`UPDATE errors.issue_links SET issue_id = $1 WHERE issue_id = ANY($2::uuid[])`,
		`UPDATE errors.issue_aliases SET issue_id = $1 WHERE issue_id = ANY($2::uuid[])`,
		`INSERT INTO errors.issue_aliases (project_id, fingerprint, issue_id) SELECT project_id, fingerprint, $1 FROM errors.issues
			WHERE id = ANY($2::uuid[]) ON CONFLICT (project_id, fingerprint) DO UPDATE SET issue_id = $1`,
		`UPDATE errors.issues i SET event_count = a.n, sampled_events = a.s, first_seen = a.f, last_seen = a.l,
				level = COALESCE((ARRAY['debug','info','warning','error','fatal'])[a.level], i.level),
				user_count = (SELECT count(*) FROM errors.issue_users WHERE issue_id = $1),
				first_release = COALESCE((SELECT first_release FROM errors.issues WHERE (id = $1 OR id = ANY($2::uuid[])) AND first_release <> ''
					ORDER BY first_seen LIMIT 1), ''),
				last_release = COALESCE((SELECT last_release FROM errors.issues WHERE (id = $1 OR id = ANY($2::uuid[])) AND last_release <> ''
					ORDER BY last_seen DESC LIMIT 1), '')
			FROM (SELECT sum(event_count) AS n, sum(sampled_events) AS s,
					max(array_position(ARRAY['debug','info','warning','error','fatal'], level)) AS level, min(first_seen) AS f, max(last_seen) AS l FROM errors.issues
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

// Fingerprint is one grouping fingerprint of an issue: its own (primary) or one merged into it.
type Fingerprint struct {
	ID       string     `json:"id"` // hex
	Primary  bool       `json:"primary"`
	Events   int64      `json:"events"` // stored events that arrived with it
	Title    string     `json:"title"`  // of its latest stored event, "" without one
	LastSeen *time.Time `json:"lastSeen"`
}

func (m *Module) listFingerprints(w http.ResponseWriter, r *http.Request) error {
	iss, err := m.loadIssue(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	// One pass over the issue's events, whatever the number of fingerprints.
	rows, _ := m.deps.Pool.Query(ctx, `WITH e AS (SELECT fingerprint AS fp, count(*) AS n, (array_agg(id ORDER BY timestamp DESC))[1] AS last
			FROM errors.events WHERE issue_id = $1 GROUP BY fingerprint)
		SELECT encode(f.fp, 'hex'), f.fp = i.fingerprint, COALESCE(e.n, 0), l.received_at, l.data,
			COALESCE((SELECT n FROM e WHERE fp IS NULL), 0)
		FROM errors.issues i,
			LATERAL (SELECT i.fingerprint AS fp UNION SELECT fingerprint FROM errors.issue_aliases WHERE issue_id = $1) f
			LEFT JOIN e ON e.fp = f.fp
			LEFT JOIN errors.events l ON l.id = e.last
		WHERE i.id = $1 ORDER BY 2 DESC, 3 DESC, 1`, iss.ID)
	out := []Fingerprint{}
	var f Fingerprint
	var data []byte
	var unattributed int64
	if _, err := pgx.ForEachRow(rows, []any{&f.ID, &f.Primary, &f.Events, &f.LastSeen, &data, &unattributed}, func() error {
		f.Title = ""
		if data != nil {
			var ev normalized
			if json.Unmarshal(data, &ev.Event) == nil {
				f.Title = title(&ev)
			}
		}
		out = append(out, f)
		return nil
	}); err != nil {
		return fmt.Errorf("query fingerprints: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"fingerprints": out, "unattributed": unattributed})
	return nil
}

func (m *Module) unmergeIssue(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Fingerprints []string `json:"fingerprints"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Fingerprints) < 1 || len(in.Fingerprints) > maxBulk {
		return kernel.Invalid(map[string]string{"fingerprints": fmt.Sprintf("must list 1 to %d fingerprints", maxBulk)})
	}
	var fps [][]byte
	seen := map[string]bool{}
	for _, s := range in.Fingerprints {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != sha256Size {
			return kernel.Invalid(map[string]string{"fingerprints": "must be fingerprint IDs of this issue"})
		}
		if !seen[string(b)] {
			seen[string(b)] = true
			fps = append(fps, b)
		}
	}
	n, ok := issueNumber(r)
	if !ok {
		return errIssueNotFound
	}
	ctx, p := r.Context(), project(r.Context())
	var origID, newID string
	var newNumber int64
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var err error
		origID, newID, newNumber, err = unmerge(ctx, tx, p.ID, n, fps)
		return err
	})
	if err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.issue.unmerged", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "issue", TargetID: origID, Meta: map[string]any{"number": n, "newIssue": newNumber, "fingerprints": len(fps)}})
	var a args
	list, err := m.issues(ctx, issueSQL(&a, "", false)+" WHERE i.id = "+a.add(newID), a)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"issue": list[0]})
	return nil
}

const sha256Size = 32

// unmerge moves the alias fingerprints fps of the project's issue number (and their stored events)
// into a new issue inside tx (see the comment at the top). It returns both issues' IDs and the new number.
// ponytail: an event whose ingest looked up the alias just before the unmerge committed still lands
// on the original issue; rare, and it is only counted there.
func unmerge(ctx context.Context, tx pgx.Tx, projectID string, number int64, fps [][]byte) (origID, newID string, newNumber int64, err error) {
	if err := tx.QueryRow(ctx, `SELECT id::text FROM errors.issues WHERE project_id = $1 AND number = $2 FOR UPDATE`,
		projectID, number).Scan(&origID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", 0, errIssueNotFound
		}
		return "", "", 0, fmt.Errorf("lock issue: %w", err)
	}
	var aliases int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM errors.issue_aliases WHERE project_id = $1 AND issue_id = $2 AND fingerprint = ANY($3)`,
		projectID, origID, fps).Scan(&aliases); err != nil {
		return "", "", 0, fmt.Errorf("check fingerprints: %w", err)
	}
	if aliases != len(fps) {
		return "", "", 0, kernel.Invalid(map[string]string{"fingerprints": "must be fingerprints merged into this issue, not its own"})
	}
	// The moved events: the oldest names the new issue (an issue keeps its first event's title).
	var moved int64
	var first, last *time.Time
	var levelPos *int32
	var firstRelease, lastRelease string
	var oldest []byte
	if err := tx.QueryRow(ctx, `SELECT count(*), min(received_at), max(received_at),
			max(array_position(ARRAY['debug','info','warning','error','fatal'], level)),
			COALESCE((array_agg(release ORDER BY received_at) FILTER (WHERE release <> ''))[1], ''),
			COALESCE((array_agg(release ORDER BY received_at DESC) FILTER (WHERE release <> ''))[1], ''),
			(array_agg(data ORDER BY received_at))[1]
		FROM errors.events WHERE project_id = $1 AND issue_id = $2 AND fingerprint = ANY($3)`, projectID, origID, fps).Scan(
		&moved, &first, &last, &levelPos, &firstRelease, &lastRelease, &oldest); err != nil {
		return "", "", 0, fmt.Errorf("summarize events: %w", err)
	}
	if moved == 0 {
		return "", "", 0, kernel.Invalid(map[string]string{"fingerprints": "have no stored events to move (merged before unmerge existed, or removed by retention)"})
	}
	var n normalized
	if err := json.Unmarshal(oldest, &n.Event); err != nil {
		return "", "", 0, fmt.Errorf("decode event: %w", err)
	}
	level := n.Level
	if levelPos != nil {
		level = [...]string{"debug", "info", "warning", "error", "fatal"}[*levelPos-1]
	}
	if err := tx.QueryRow(ctx, `INSERT INTO errors.issue_counters (project_id, last_number) VALUES ($1, 1)
		ON CONFLICT (project_id) DO UPDATE SET last_number = errors.issue_counters.last_number + 1
		RETURNING last_number`, projectID).Scan(&newNumber); err != nil {
		return "", "", 0, fmt.Errorf("allocate issue number: %w", err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO errors.issues (project_id, number, fingerprint, title, culprit, type, level, platform,
			first_seen, last_seen, event_count, first_release, last_release)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id::text`,
		projectID, newNumber, fps[0], title(&n), culprit(&n), issueType(&n), level, n.Platform, first, last, moved,
		firstRelease, lastRelease).Scan(&newID); err != nil {
		return "", "", 0, fmt.Errorf("insert issue: %w", err)
	}
	o, nw := origID, newID
	for _, q := range []struct {
		sql  string
		args []any
	}{
		// The first fingerprint is the new issue's own, the others become its aliases.
		{`DELETE FROM errors.issue_aliases WHERE project_id = $1 AND fingerprint = $2`, []any{projectID, fps[0]}},
		{`UPDATE errors.issue_aliases SET issue_id = $2 WHERE project_id = $3 AND issue_id = $1 AND fingerprint = ANY($4)`, []any{o, nw, projectID, fps}},
		{`UPDATE errors.events SET issue_id = $2 WHERE project_id = $3 AND issue_id = $1 AND fingerprint = ANY($4)`, []any{o, nw, projectID, fps}},
		{`INSERT INTO errors.issue_environments (issue_id, environment, first_seen, last_seen, event_count)
			SELECT $1, environment, min(received_at), max(received_at), count(*) FROM errors.events WHERE issue_id = $1 GROUP BY environment`, []any{nw}},
		{`UPDATE errors.issue_environments x SET event_count = x.event_count - n.event_count
			FROM errors.issue_environments n WHERE n.issue_id = $2 AND x.issue_id = $1 AND x.environment = n.environment`, []any{o, nw}},
		{`DELETE FROM errors.issue_environments WHERE issue_id = $1 AND event_count <= 0`, []any{o}},
		// Like ingest's userKey (and migration 0008).
		{`INSERT INTO errors.issue_users (issue_id, user_key)
			SELECT DISTINCT $1::uuid, sha256(convert_to(k, 'UTF8')) FROM (SELECT CASE
				WHEN COALESCE(data->'user'->>'id', '') <> '' THEN 'id:' || (data->'user'->>'id')
				WHEN COALESCE(data->'user'->>'email', '') <> '' THEN 'email:' || (data->'user'->>'email')
				WHEN COALESCE(data->'user'->>'username', '') <> '' THEN 'username:' || (data->'user'->>'username')
				WHEN COALESCE(data->'user'->>'ip_address', '') <> '' THEN 'ip:' || (data->'user'->>'ip_address')
			END AS k FROM errors.events WHERE issue_id = $1) u WHERE k IS NOT NULL`, []any{nw}},
		{`UPDATE errors.issues SET user_count = (SELECT count(*) FROM errors.issue_users WHERE issue_id = $1) WHERE id = $1`, []any{nw}},
		{`UPDATE errors.issues i SET event_count = GREATEST(i.event_count - $2, 0),
				last_seen = COALESCE(r.last_seen, i.last_seen), last_release = COALESCE(r.release, i.last_release)
			FROM (SELECT max(received_at) AS last_seen,
					(array_agg(release ORDER BY received_at DESC) FILTER (WHERE release <> ''))[1] AS release
				FROM errors.events WHERE issue_id = $1) r
			WHERE i.id = $1`, []any{o, moved}},
	} {
		if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
			return "", "", 0, fmt.Errorf("unmerge issue: %w", err)
		}
	}
	return origID, newID, newNumber, nil
}
