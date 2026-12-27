// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// issueHourlyCap: events stored per issue and UTC hour (PULSEWARD_ERRORS_ISSUE_HOURLY_CAP, default
// 1000, 0 = no cap). Beyond it an event only counts on its issue (events, last seen, environment,
// release, users, sampled_events) and is not stored, unless it reopens the issue.
var issueHourlyCap = kernel.NewSetting("errors.issue_hourly_cap", "Errors: events stored per issue and hour", "PULSEWARD_ERRORS_ISSUE_HOURLY_CAP", 1000, 0, 1_000_000)

// save stores one event and updates its issue, in one transaction. A duplicate event_id rolls
// everything back and is not counted; the caller still answers 200. An event over its
// issue's hourly cap is counted but not stored (no duplicate check, no per-event alerts).
// first_seen/last_seen use the receive time, not the SDK clock.
func (m *Module) save(ctx context.Context, projectID string, n *normalized, data []byte) (counted bool, err error) {
	tx, err := m.deps.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // no-op after commit

	ev := &n.Event
	fp := n.hash
	issueID, prev, prevRelease, reopen, capped, err := m.upsertIssue(ctx, tx, projectID, fp, n)
	if err != nil {
		return false, err
	}
	user := userKey(ev.User)
	var eventRowID string
	if !capped {
		err = tx.QueryRow(ctx, `INSERT INTO errors.events (project_id, issue_id, event_id, timestamp, received_at, environment, release, level, data, fingerprint, user_key)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT (project_id, event_id) DO NOTHING RETURNING id::text`,
			projectID, issueID, ev.EventID, ev.Timestamp, ev.ReceivedAt, ev.Environment, ev.Release, ev.Level, data, fp, user).Scan(&eventRowID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil // duplicate: deferred rollback
		}
		if err != nil {
			return false, fmt.Errorf("insert event: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO errors.issue_environments (issue_id, environment, first_seen, last_seen, event_count)
		VALUES ($1, $2, $3, $3, 1)
		ON CONFLICT (issue_id, environment) DO UPDATE SET last_seen = GREATEST(errors.issue_environments.last_seen, EXCLUDED.last_seen),
			event_count = errors.issue_environments.event_count + 1`, issueID, ev.Environment, ev.ReceivedAt); err != nil {
		return false, fmt.Errorf("upsert issue environment: %w", err)
	}
	if ev.Release != "" {
		// Only creates the row (first_seen); DO NOTHING locks no existing row. Every event of a
		// deployed release updating one row serialized a project at ~100 events/s: the counts go
		// through releaseCounts after the commit instead.
		if _, err := tx.Exec(ctx, `INSERT INTO errors.releases (project_id, version, first_seen, last_seen, event_count)
			VALUES ($1, $2, $3, $3, 0) ON CONFLICT (project_id, version) DO NOTHING`, projectID, ev.Release, ev.ReceivedAt); err != nil {
			return false, fmt.Errorf("insert release: %w", err)
		}
	}
	if user != nil {
		if _, err := tx.Exec(ctx, `WITH u AS (INSERT INTO errors.issue_users (issue_id, user_key) VALUES ($1, $2)
				ON CONFLICT DO NOTHING RETURNING 1)
			UPDATE errors.issues SET user_count = user_count + 1 WHERE id = $1 AND EXISTS (SELECT 1 FROM u)`, issueID, user); err != nil {
			return false, fmt.Errorf("count user: %w", err)
		}
		if prev == "ignored" && reopen == "" {
			var met bool
			if err := tx.QueryRow(ctx, `SELECT status = 'ignored' AND COALESCE(user_count >= ignore_users, false) FROM errors.issues WHERE id = $1`,
				issueID).Scan(&met); err != nil {
				return false, fmt.Errorf("check ignored users: %w", err)
			}
			if met {
				if err := reopenIssue(ctx, tx, issueID, reopenUsers, ev.Release); err != nil {
					return false, err
				}
				reopen = reopenUsers
			}
		}
	}
	if capped && reopen == "" {
		// A counted-only event stores nothing that must survive a crash, but holds the issue row
		// lock until the WAL flush: at ~3 ms that caps a hot issue at ~200 events/s. Without the
		// flush ~950/s; a crash loses at most the counters of the last ~0.6 s.
		if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = off`); err != nil {
			return false, fmt.Errorf("async commit: %w", err)
		}
	}
	var fired []firing
	if !capped {
		// ponytail: a capped event that meets an ignore-until-users condition reopens without an alert.
		fired = m.evalAlerts(ctx, tx, ingestAlert{issueID: issueID, eventRowID: eventRowID, prev: prev, prevRelease: prevRelease, reopen: reopen, ev: ev})
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	if ev.Release != "" {
		countRelease(projectID, ev.Release, ev.ReceivedAt)
	}
	m.deliver(context.WithoutCancel(ctx), fired) // the event is stored: a client gone now must not lose its alert
	return true, nil
}

// upsertIssue counts the event on the issue with fingerprint fp, creating the issue if needed.
// prev and prevRelease are the issue's status and last release before the event, "" for a new
// issue; reopen says why the event returned it to unresolved ("" = it did not, see reopenReason);
// capped says the issue already stored issueHourlyCap events this hour (counted in sampled_events).
// The issue keeps the title, culprit and type of its first event (Sentry's grouping keeps them
// stable; a later event's message must not rename the issue) and the highest level seen.
func (m *Module) upsertIssue(ctx context.Context, tx pgx.Tx, projectID string, fp []byte, n *normalized) (id, prev, prevRelease, reopen string, capped bool, err error) {
	ev := &n.Event
	hour := ev.ReceivedAt.UTC().Truncate(time.Hour)
	for range 2 {
		var s issueState
		// Locked, so concurrent events of the issue see each other's status change.
		err = tx.QueryRow(ctx, `SELECT i.id::text, i.status, i.level, i.last_release, i.resolution, i.resolved_after,
				i.ignore_until, i.event_count, i.ignore_events, i.ignore_rate,
				(SELECT r.first_seen FROM errors.releases r WHERE r.project_id = $1 AND r.version = $3),
				EXISTS (SELECT 1 FROM errors.issue_environments x WHERE x.issue_id = i.id AND x.environment = $4
					AND x.first_seen <= i.status_changed_at),
				i.hour_start = $5 AND i.hour_events > 0, i.hour_events
			FROM errors.issues i WHERE i.project_id = $1 AND i.id = COALESCE(
				(SELECT issue_id FROM errors.issue_aliases WHERE project_id = $1 AND fingerprint = $2),
				(SELECT id FROM errors.issues WHERE project_id = $1 AND fingerprint = $2))
			FOR UPDATE OF i`, projectID, fp, ev.Release, ev.Environment, hour).Scan(&s.id, &s.status, &s.level, &s.lastRelease, &s.resolution, &s.resolvedAfter,
			&s.ignoreUntil, &s.eventCount, &s.ignoreEvents, &s.ignoreRate, &s.releaseSeen, &s.envSeen, &s.sameHour, &s.hourEvents)
		if err == nil {
			if reopen, err = m.reopenReason(ctx, tx, &s, ev); err != nil {
				return "", "", "", "", false, err
			}
			hourCap := int64(issueHourlyCap.Get())
			capped = reopen == "" && hourCap > 0 && s.sameHour && s.hourEvents >= hourCap
			level := s.level
			if levelRank[ev.Level] > levelRank[level] {
				level = ev.Level
			}
			if _, err := tx.Exec(ctx, `UPDATE errors.issues SET
					last_seen = GREATEST(last_seen, $2), event_count = event_count + 1, level = $3,
					culprit = CASE WHEN culprit = '' THEN $4 ELSE culprit END,
					type = CASE WHEN type = '' THEN $5 ELSE type END,
					last_release = CASE WHEN $6 <> '' THEN $6 ELSE last_release END,
					first_release = CASE WHEN first_release = '' THEN $6 ELSE first_release END,
					hour_events = CASE WHEN hour_start = $7 THEN hour_events + 1 ELSE 1 END, hour_start = $7,
					sampled_events = sampled_events + $8::int
				WHERE id = $1`, s.id, ev.ReceivedAt, level, culprit(n), issueType(n), ev.Release, hour, b2i(capped)); err != nil {
				return "", "", "", "", false, fmt.Errorf("update issue: %w", err)
			}
			if reopen != "" {
				if err := reopenIssue(ctx, tx, s.id, reopen, ev.Release); err != nil {
					return "", "", "", "", false, err
				}
			}
			return s.id, s.status, s.lastRelease, reopen, capped, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", "", "", "", false, fmt.Errorf("find issue: %w", err)
		}
		// New issue. The counter row lock serializes creators in a project; a number lost to a race
		// is fine, numbers are never reused.
		var number int64
		if err := tx.QueryRow(ctx, `INSERT INTO errors.issue_counters (project_id, last_number) VALUES ($1, 1)
			ON CONFLICT (project_id) DO UPDATE SET last_number = errors.issue_counters.last_number + 1
			RETURNING last_number`, projectID).Scan(&number); err != nil {
			return "", "", "", "", false, fmt.Errorf("allocate issue number: %w", err)
		}
		err = tx.QueryRow(ctx, `INSERT INTO errors.issues (project_id, number, fingerprint, title, culprit, type, level, platform,
				first_seen, last_seen, event_count, first_release, last_release, hour_start, hour_events)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $9, 1, $10, $10, $11, 1
			WHERE NOT EXISTS (SELECT 1 FROM errors.issue_aliases WHERE project_id = $1 AND fingerprint = $3)
			ON CONFLICT (project_id, fingerprint) DO NOTHING RETURNING id::text`,
			projectID, number, fp, title(n), culprit(n), issueType(n), ev.Level, ev.Platform, ev.ReceivedAt, ev.Release, hour).Scan(&id)
		if err == nil {
			return id, "", "", "", false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", "", "", "", false, fmt.Errorf("insert issue: %w", err)
		}
		// Another event created it meanwhile, or a merge made it an alias: count this one on it.
	}
	return "", "", "", "", false, fmt.Errorf("update issue after race: %w", err)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// issueState is the locked issue row as an arriving event sees it.
type issueState struct {
	id, status, level, lastRelease, resolution string
	resolvedAfter, ignoreUntil                 *time.Time
	eventCount                                 int64
	ignoreEvents                               *int64
	ignoreRate                                 *int64
	releaseSeen                                *time.Time // first_seen of the event's release, nil if it is new
	envSeen                                    bool       // the issue was seen in the event's environment before its last status change
	sameHour                                   bool       // hour_events counts the event's UTC hour
	hourEvents                                 int64
}

// Why an issue returned to unresolved: an event reopened a resolved issue, or an ignore condition held.
const (
	reopenRegression = "regression"
	reopenUntil      = "until"
	reopenEvents     = "events"
	reopenUsers      = "users"
	reopenEscalating = "escalating"
)

// reopenReason decides whether ev returns issue s to unresolved.
//   - Resolved: any event reopens it, unless it was resolved in a release (next or a given one):
//     then only events of a release first seen after resolved_after do (a release new to the
//     project counts as now), and only from an environment the issue had been seen in when it
//     was resolved (a preview deployment's release and environment do not reopen a production
//     issue); events without a release never do.
//   - Ignored: until a time, until event_count reaches ignore_events, or until escalating (more
//     events in the last hour than ignore_rate). The user condition is checked in save after the
//     user is counted.
func (m *Module) reopenReason(ctx context.Context, tx pgx.Tx, s *issueState, ev *Event) (string, error) {
	switch s.status {
	case "resolved":
		if s.resolution == "" || s.resolvedAfter == nil {
			return reopenRegression, nil
		}
		seen := ev.ReceivedAt
		if s.releaseSeen != nil {
			seen = *s.releaseSeen
		}
		if ev.Release != "" && s.envSeen && seen.After(*s.resolvedAfter) {
			return reopenRegression, nil
		}
	case "ignored":
		switch {
		case s.ignoreUntil != nil && !ev.ReceivedAt.Before(*s.ignoreUntil):
			return reopenUntil, nil
		case s.ignoreEvents != nil && s.eventCount+1 >= *s.ignoreEvents:
			return reopenEvents, nil
		case s.ignoreRate != nil && s.sameHour && s.hourEvents >= *s.ignoreRate:
			return reopenEscalating, nil // this clock hour alone (counts capped events too)
		case s.ignoreRate != nil:
			// Reads at most ignore_rate index entries (events_issue_idx); this event is not stored yet.
			var n int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM errors.events WHERE issue_id = $1
				AND timestamp > $2::timestamptz - interval '1 hour' LIMIT $3) x`, s.id, ev.ReceivedAt, *s.ignoreRate).Scan(&n); err != nil {
				return "", fmt.Errorf("count escalation: %w", err)
			}
			if n >= *s.ignoreRate {
				return reopenEscalating, nil
			}
		}
	}
	return "", nil
}

// clearStatusDetails resets the resolve and ignore conditions (SET list of errors.issues).
const clearStatusDetails = `resolution = '', resolution_release = '', resolved_after = NULL,
	ignore_until = NULL, ignore_events = NULL, ignore_users = NULL, ignore_rate = NULL`

// reopenIssue returns issue id to unresolved and records why in its activity: a regression (with
// the event's release) or the ignore condition that held.
func reopenIssue(ctx context.Context, db execer, id, reason, release string) error {
	kind, data := "unignored", map[string]any{"reason": reason}
	if reason == reopenRegression {
		kind, data = "regression", map[string]any{"release": release}
	}
	if _, err := db.Exec(ctx, `WITH u AS (UPDATE errors.issues SET status = 'unresolved', status_changed_at = now(),
			status_changed_by = NULL, auto_reopened = true, `+clearStatusDetails+` WHERE id = $1 RETURNING id)
		INSERT INTO errors.issue_activity (issue_id, kind, data) SELECT id, $2::text, $3::jsonb FROM u`, id, kind, data); err != nil {
		return fmt.Errorf("reopen issue: %w", err)
	}
	return nil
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
