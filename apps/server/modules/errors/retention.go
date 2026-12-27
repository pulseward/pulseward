// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"fmt"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Retention: events older than Module.retention (default 90 days, minimum 1) are deleted
// hourly, then issues and releases not seen since the cutoff (issues only once no events are left)
// and user feedback received before it, and inbound filter and session counts of older days.

const (
	retentionEvery   = time.Hour
	retentionBatch   = 10000
	defaultRetention = 90
)

// Settings implements kernel.Configurable.
func (m *Module) Settings() []*kernel.Setting {
	return []*kernel.Setting{m.retention, rate, issueHourlyCap, storeIP}
}

func (m *Module) runRetention(ctx context.Context) error {
	t := time.NewTicker(retentionEvery)
	defer t.Stop()
	for {
		days := m.retention.Get()
		ev, is, rel, err := m.retain(ctx, time.Now().AddDate(0, 0, -days))
		if err == nil {
			err = m.orgRetain(ctx, days)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			m.deps.Log.Error("errors retention", "err", err)
		} else if ev+is+rel > 0 {
			m.deps.Log.Info("errors retention", "events", ev, "issues", is, "releases", rel)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// orgRetain applies the shorter retention of orgs that have one (core/usage) to their projects.
func (m *Module) orgRetain(ctx context.Context, globalDays int) error {
	rules, err := m.deps.Usage.Retention(ctx, "errors", globalDays)
	if err != nil {
		return err
	}
	for _, r := range rules {
		if len(r.ProjectIDs) == 0 {
			continue // retain without projects would apply the cutoff to every org
		}
		if _, _, _, err := m.retain(ctx, time.Now().AddDate(0, 0, -r.Days), r.ProjectIDs...); err != nil {
			return err
		}
	}
	return nil
}

// retain deletes what is older than cutoff, in batches, and returns the deleted counts. With
// projects, only theirs (an org's shorter retention); events are then found through
// events_project_idx: an event's timestamp is never more than a minute after its arrival.
func (m *Module) retain(ctx context.Context, cutoff time.Time, projects ...string) (events, issues, releases int64, err error) {
	var args []any
	scope, evScope := "", "received_at < $1"
	if projects != nil {
		args = []any{projects}
		scope = " AND project_id = ANY($3::uuid[])"
		evScope = "project_id = ANY($3::uuid[]) AND timestamp < $1::timestamptz + interval '1 minute' AND received_at < $1"
	}
	if events, err = m.deleteBatches(ctx, `DELETE FROM errors.events WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.events WHERE `+evScope+` LIMIT $2))`, cutoff, args...); err != nil {
		return
	}
	if issues, err = m.deleteBatches(ctx, `DELETE FROM errors.issues WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.issues i WHERE last_seen < $1`+scope+`
			AND NOT EXISTS (SELECT 1 FROM errors.events e WHERE e.issue_id = i.id) LIMIT $2))`, cutoff, args...); err != nil {
		return
	}
	if releases, err = m.deleteBatches(ctx, `DELETE FROM errors.releases WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.releases WHERE last_seen < $1`+scope+` LIMIT $2))`, cutoff, args...); err != nil {
		return
	}
	if _, err = m.deleteBatches(ctx, `DELETE FROM errors.user_reports WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.user_reports WHERE created_at < $1`+scope+` LIMIT $2))`, cutoff, args...); err != nil {
		return
	}
	for _, table := range []string{"errors.filter_stats", "errors.release_sessions"} {
		sql, a := `DELETE FROM `+table+` WHERE day < $1::date`, []any{cutoff}
		if projects != nil {
			sql, a = sql+` AND project_id = ANY($2::uuid[])`, append(a, projects)
		}
		if _, err = m.deps.Pool.Exec(ctx, sql, a...); err != nil {
			err = fmt.Errorf("retention delete %s: %w", table, err)
			return
		}
	}
	return
}

// deleteBatches runs sql ($1 = cutoff, $2 = batch size, then extra) until a batch deletes less.
func (m *Module) deleteBatches(ctx context.Context, sql string, cutoff time.Time, extra ...any) (int64, error) {
	var total int64
	for {
		tag, err := m.deps.Pool.Exec(ctx, sql, append([]any{cutoff, retentionBatch}, extra...)...)
		if err != nil {
			return total, fmt.Errorf("retention delete: %w", err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < retentionBatch {
			return total, nil
		}
	}
}
