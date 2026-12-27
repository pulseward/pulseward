// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// stored is what Observe keeps per project, for kernel.Storer (core/usage's project page). Each
// kind deletes through its own day partitions; the cutoff is a day.
var stored = []partition.Data{
	{Stored: kernel.Stored{Kind: "logs", Label: "Logs"}, Table: "observe.logs", Scope: "project_id = $1::uuid",
		Set: &partition.Set{Schema: "observe", Tables: []string{"logs"}}},
	{Stored: kernel.Stored{Kind: "spans", Label: "Spans", Note: "With the per-minute span rollups behind the service charts."}, Table: "observe.spans", Scope: "project_id = $1::uuid",
		Set:  &partition.Set{Schema: "observe", Tables: []string{"spans", "span_rollups"}},
		With: []partition.Rows{{Table: "observe.span_rollups", Scope: "project_id = $1::uuid"}}},
	{Stored: kernel.Stored{Kind: "metrics", Label: "Metric points"}, Table: "observe.metric_points", Scope: "project_id = $1::uuid",
		Set: &partition.Set{Schema: "observe", Tables: []string{"metric_points"}}},
}

// Stored implements kernel.Storer.
func (m *Module) Stored(ctx context.Context, projectID string) ([]kernel.Stored, error) {
	return partition.Stored(ctx, m.deps.Pool, stored, projectID)
}

// Purge implements kernel.Storer.
func (m *Module) Purge(ctx context.Context, projectID, kind string, before time.Time) (int64, error) {
	return partition.Purge(ctx, m.deps.Pool, stored, projectID, kind, before)
}
