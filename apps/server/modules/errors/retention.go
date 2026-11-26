package errors

import (
	"context"
	"fmt"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/config"
)

// Retention: events older than PULSEWARD_ERRORS_RETENTION_DAYS (default 90, minimum 1) are deleted
// hourly, then issues and releases not seen since the cutoff (issues only once no events are left)
// and user feedback received before it, and inbound filter counts of older days.

const (
	retentionEvery   = time.Hour
	retentionBatch   = 10000
	defaultRetention = 90
)

func retentionDays() int { return config.Int("PULSEWARD_ERRORS_RETENTION_DAYS", defaultRetention, 1) }

func (m *Module) runRetention(ctx context.Context) error {
	days := retentionDays()
	t := time.NewTicker(retentionEvery)
	defer t.Stop()
	for {
		ev, is, rel, err := m.retain(ctx, time.Now().AddDate(0, 0, -days))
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

// retain deletes what is older than cutoff, in batches, and returns the deleted counts.
func (m *Module) retain(ctx context.Context, cutoff time.Time) (events, issues, releases int64, err error) {
	if events, err = m.deleteBatches(ctx, `DELETE FROM errors.events WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.events WHERE received_at < $1 LIMIT $2))`, cutoff); err != nil {
		return
	}
	if issues, err = m.deleteBatches(ctx, `DELETE FROM errors.issues WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.issues i WHERE last_seen < $1
			AND NOT EXISTS (SELECT 1 FROM errors.events e WHERE e.issue_id = i.id) LIMIT $2))`, cutoff); err != nil {
		return
	}
	if releases, err = m.deleteBatches(ctx, `DELETE FROM errors.releases WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.releases WHERE last_seen < $1 LIMIT $2))`, cutoff); err != nil {
		return
	}
	if _, err = m.deleteBatches(ctx, `DELETE FROM errors.user_reports WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM errors.user_reports WHERE created_at < $1 LIMIT $2))`, cutoff); err != nil {
		return
	}
	if _, err = m.deps.Pool.Exec(ctx, `DELETE FROM errors.filter_stats WHERE day < $1::date`, cutoff); err != nil {
		err = fmt.Errorf("retention delete filter stats: %w", err)
	}
	return
}

func (m *Module) deleteBatches(ctx context.Context, sql string, cutoff time.Time) (int64, error) {
	var total int64
	for {
		tag, err := m.deps.Pool.Exec(ctx, sql, cutoff, retentionBatch)
		if err != nil {
			return total, fmt.Errorf("retention delete: %w", err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < retentionBatch {
			return total, nil
		}
	}
}
