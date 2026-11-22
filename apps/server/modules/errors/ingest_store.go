package errors

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// save stores one event and updates its issue, in one transaction. A duplicate event_id rolls
// everything back, so nothing is counted twice; the caller still answers 200.
// first_seen/last_seen use the receive time, not the SDK clock.
func (m *Module) save(ctx context.Context, projectID string, n *normalized, data []byte) error {
	tx, err := m.deps.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // no-op after commit

	ev := &n.Event
	fp := fingerprint(n)
	issueID, prev, prevRelease, err := m.upsertIssue(ctx, tx, projectID, fp, n)
	if err != nil {
		return err
	}
	var eventRowID string
	err = tx.QueryRow(ctx, `INSERT INTO errors.events (project_id, issue_id, event_id, timestamp, received_at, environment, release, level, data)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (project_id, event_id) DO NOTHING RETURNING id::text`,
		projectID, issueID, ev.EventID, ev.Timestamp, ev.ReceivedAt, ev.Environment, ev.Release, ev.Level, data).Scan(&eventRowID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // duplicate: deferred rollback
	}
	if err != nil {
		return fmt.Errorf("insert event: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO errors.issue_environments (issue_id, environment, first_seen, last_seen, event_count)
		VALUES ($1, $2, $3, $3, 1)
		ON CONFLICT (issue_id, environment) DO UPDATE SET last_seen = GREATEST(errors.issue_environments.last_seen, EXCLUDED.last_seen),
			event_count = errors.issue_environments.event_count + 1`, issueID, ev.Environment, ev.ReceivedAt); err != nil {
		return fmt.Errorf("upsert issue environment: %w", err)
	}
	if ev.Release != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO errors.releases (project_id, version, first_seen, last_seen, event_count)
			VALUES ($1, $2, $3, $3, 1)
			ON CONFLICT (project_id, version) DO UPDATE SET last_seen = GREATEST(errors.releases.last_seen, EXCLUDED.last_seen),
				event_count = errors.releases.event_count + 1`, projectID, ev.Release, ev.ReceivedAt); err != nil {
			return fmt.Errorf("upsert release: %w", err)
		}
	}
	if k := userKey(ev.User); k != nil {
		if _, err := tx.Exec(ctx, `WITH u AS (INSERT INTO errors.issue_users (issue_id, user_key) VALUES ($1, $2)
				ON CONFLICT DO NOTHING RETURNING 1)
			UPDATE errors.issues SET user_count = user_count + 1 WHERE id = $1 AND EXISTS (SELECT 1 FROM u)`, issueID, k); err != nil {
			return fmt.Errorf("count user: %w", err)
		}
	}
	fired := m.evalAlerts(ctx, tx, ingestAlert{issueID: issueID, eventRowID: eventRowID, prev: prev, prevRelease: prevRelease, ev: ev})
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	m.deliver(ctx, fired)
	return nil
}

// upsertIssue counts the event on the issue with fingerprint fp, creating the issue if needed.
// prev and prevRelease are the issue's status and last release before the event, "" for a new issue.
func (m *Module) upsertIssue(ctx context.Context, tx pgx.Tx, projectID string, fp []byte, n *normalized) (id, prev, prevRelease string, err error) {
	ev := &n.Event
	t, c, typ := title(n), culprit(n), issueType(n)
	update := func() (id, prev, prevRelease string, err error) {
		// SET expressions see the old row, so every CASE tests the status before this update.
		err = tx.QueryRow(ctx, `UPDATE errors.issues SET
				last_seen = GREATEST(last_seen, $3), event_count = event_count + 1,
				title = $4, culprit = $5, type = $6, level = $7,
				last_release = CASE WHEN $8 <> '' THEN $8 ELSE last_release END,
				first_release = CASE WHEN first_release = '' THEN $8 ELSE first_release END,
				status = CASE WHEN status = 'resolved' THEN 'unresolved' ELSE status END,
				status_changed_at = CASE WHEN status = 'resolved' THEN now() ELSE status_changed_at END,
				status_changed_by = CASE WHEN status = 'resolved' THEN NULL ELSE status_changed_by END
			WHERE project_id = $1 AND id = COALESCE(
				(SELECT issue_id FROM errors.issue_aliases WHERE project_id = $1 AND fingerprint = $2),
				(SELECT id FROM errors.issues WHERE project_id = $1 AND fingerprint = $2))
			RETURNING id::text, old.status, old.last_release`,
			projectID, fp, ev.ReceivedAt, t, c, typ, ev.Level, ev.Release).Scan(&id, &prev, &prevRelease)
		return id, prev, prevRelease, err
	}
	id, prev, prevRelease, err = update()
	if err == nil {
		return id, prev, prevRelease, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", fmt.Errorf("update issue: %w", err)
	}
	// New issue. The counter row lock serializes creators in a project; a number lost to a race
	// is fine, numbers are never reused.
	var number int64
	if err := tx.QueryRow(ctx, `INSERT INTO errors.issue_counters (project_id, last_number) VALUES ($1, 1)
		ON CONFLICT (project_id) DO UPDATE SET last_number = errors.issue_counters.last_number + 1
		RETURNING last_number`, projectID).Scan(&number); err != nil {
		return "", "", "", fmt.Errorf("allocate issue number: %w", err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO errors.issues (project_id, number, fingerprint, title, culprit, type, level, platform,
			first_seen, last_seen, event_count, first_release, last_release)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, 1, $10, $10)
		ON CONFLICT (project_id, fingerprint) DO NOTHING RETURNING id::text`,
		projectID, number, fp, t, c, typ, ev.Level, ev.Platform, ev.ReceivedAt, ev.Release).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		if id, prev, prevRelease, err = update(); err != nil {
			return "", "", "", fmt.Errorf("update issue after race: %w", err)
		}
		return id, prev, prevRelease, nil
	}
	if err != nil {
		return "", "", "", fmt.Errorf("insert issue: %w", err)
	}
	return id, "", "", nil
}

// userKey identifies the event's user for the affected-users count: the SHA-256 of the first of
// id, email, username and IP (migration 0008 computes the same for old events), nil without a user.
func userKey(u map[string]any) []byte {
	for _, f := range [...]string{"id", "email", "username", "ip_address"} {
		if v := prim(u[f]); v != "" {
			prefix := f
			if f == "ip_address" {
				prefix = "ip"
			}
			h := sha256.Sum256([]byte(prefix + ":" + v))
			return h[:]
		}
	}
	return nil
}
