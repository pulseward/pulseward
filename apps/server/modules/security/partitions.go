// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
)

// Day partitions <table>_pYYYYMMDD (UTC days). ensurePartitions creates every day from the
// retention cutoff to two days ahead; Run drops days before the cutoff. Ingestion
// rejects timestamps before the cutoff, so every accepted row has a partition.

var partitions = partition.Set{Schema: "security", Tables: []string{"events"}, Lock: 7_311_044}

const (
	partitionsAhead = 2
	partitionEvery  = time.Hour
)

func (m *Module) runPartitions(ctx context.Context) error {
	return partitions.Run(ctx, m.deps.Pool, m.deps.Log, partitionEvery, m.partitionBounds)
}

func (m *Module) partitionBounds(now time.Time) (time.Time, time.Time) {
	return m.cutoff(now), m.cutoff(now).AddDate(0, 0, m.retention+partitionsAhead)
}

func (m *Module) ensurePartitions(ctx context.Context, now time.Time) (int, error) {
	first, last := m.partitionBounds(now)
	return partitions.EnsureLocked(ctx, m.deps.Pool, first, last)
}
