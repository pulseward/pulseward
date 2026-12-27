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
	return m.partitions().Run(ctx, m.deps.Pool, m.deps.Log, partitionEvery, m.partitionBounds)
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
