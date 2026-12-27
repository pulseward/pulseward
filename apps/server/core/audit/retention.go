// SPDX-License-Identifier: AGPL-3.0-only

package audit

import (
	"context"
	"fmt"
	"time"
)

// Retention: events older than Module.retention (default 365 days, 0 = forever) are deleted hourly,
// in batches.

const (
	defaultRetention = 365
	retentionEvery   = time.Hour
	retentionBatch   = 10000
)

// Run implements kernel.Runner.
func (m *Module) Run(ctx context.Context) error {
	t := time.NewTicker(retentionEvery)
	defer t.Stop()
	for {
		var n int64
		var err error
		if days := m.retention.Get(); days > 0 {
			n, err = m.retain(ctx, time.Now().AddDate(0, 0, -days))
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			m.deps.Log.Error("audit retention", "err", err)
		} else if n > 0 {
			m.deps.Log.Info("audit retention", "events", n)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (m *Module) retain(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for {
		tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM audit.events WHERE id = ANY(ARRAY(
			SELECT id FROM audit.events WHERE created_at < $1 LIMIT $2))`, cutoff, retentionBatch)
		if err != nil {
			return total, fmt.Errorf("audit retention: %w", err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < retentionBatch {
			return total, nil
		}
	}
}
