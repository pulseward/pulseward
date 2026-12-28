// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// Day partitions <table>_pYYYYMMDD (UTC days). ensurePartitions creates every day from the
// retention cutoff to two days ahead; dropPartitions drops days before the cutoff. Ingestion
// rejects timestamps before the cutoff, so every accepted row has a partition.

var partitions = partition.Set{Schema: "observe", Tables: []string{"logs", "spans", "metric_points", "span_rollups"}, Lock: 7_311_043}

// orgRows are the partitioned tables with the condition on the projects $1 of a shorter organization retention.
var orgRows = []struct {
	tables []string
	filter string
}{
	{[]string{"logs", "spans", "span_rollups"}, "project_id = ANY($1::uuid[])"},
	{[]string{"metric_points"}, projectSeries + "ANY($1::uuid[]))"},
}

const (
	partitionsAhead = 2
	partitionEvery  = time.Hour
)

// partitions is the set with the archive that has to be asked before a day is deleted.
func (m *Module) partitions() partition.Set {
	s := partitions
	s.Archive = m.deps.Archive
	return s
}

func (m *Module) runPartitions(ctx context.Context) error {
	s := m.partitions()
	s.Hold = m.beforeDrop
	return s.Run(ctx, m.deps.Pool, m.deps.Log, partitionEvery, m.partitionBounds)
}

// beforeDrop is what has to happen before days are dropped: old tables converted, metrics rolled up.
func (m *Module) beforeDrop(ctx context.Context, cutoff time.Time) func(day time.Time) bool {
	if err := m.convertOld(ctx); err != nil {
		if ctx.Err() == nil {
			m.deps.Log.Error("observe conversion", "err", err)
		}
		limit := cutoff.Add(-rollupGrace)
		if diskFull(err) { // only dropping helps
			limit = cutoff
		}
		if _, err := m.oldSet().DropLocked(ctx, m.deps.Pool, limit); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe old partitions", "err", err)
		}
		if diskFull(err) {
			return nil
		}
		// A day not converted yet must not be rolled up as empty.
		return func(d time.Time) bool { return !d.Before(cutoff.Add(-rollupGrace)) }
	}
	hold := m.rollMetrics(ctx, cutoff)
	if err := m.deleteUnused(ctx); err != nil && ctx.Err() == nil {
		m.deps.Log.Error("observe unused series and resources", "err", err)
	}
	return hold
}

func (m *Module) partitionBounds(now time.Time) (time.Time, time.Time) {
	return m.window(now).cutoff, day(now).AddDate(0, 0, partitionsAhead)
}

func (m *Module) ensurePartitions(ctx context.Context, now time.Time) (int, error) {
	first, last := m.partitionBounds(now)
	return partitions.EnsureLocked(ctx, m.deps.Pool, first, last)
}

// dropPartitions drops partitions of days before the retention cutoff.
func (m *Module) dropPartitions(ctx context.Context, now time.Time) (int, error) {
	return m.partitions().DropLocked(ctx, m.deps.Pool, m.window(now).cutoff)
}
