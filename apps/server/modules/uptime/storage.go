// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// ofProject limits check results and pings to the monitors of the project ($1).
const ofProject = "monitor_id IN (SELECT id FROM uptime.monitors WHERE project_id = $1::uuid)"

// stored is what Uptime keeps per project, for kernel.Storer (core/usage's project page).
// Monitors are configuration and never deleted here; open incidents neither.
var stored = []partition.Data{
	{Stored: kernel.Stored{Kind: "checks", Label: "Check results", Note: "Daily uptime statistics stay."}, Table: "uptime.check_results", Scope: ofProject,
		Set: &checkResults},
	{Stored: kernel.Stored{Kind: "pings", Label: "Push pings"}, Table: "uptime.pings", Scope: ofProject, Time: "received_at"},
	{Stored: kernel.Stored{Kind: "incidents", Label: "Resolved incidents", Note: "With their comments."},
		Table: "uptime.incidents", Scope: "project_id = $1 AND resolved_at IS NOT NULL", Time: "started_at", Batch: 1000,
		With: []partition.Rows{{Table: "uptime.incident_comments", Scope: "incident_id IN (SELECT id FROM uptime.incidents WHERE project_id = $1 AND resolved_at IS NOT NULL)"}}},
}

// Stored implements kernel.Storer.
func (m *Module) Stored(ctx context.Context, projectID string) ([]kernel.Stored, error) {
	return partition.Stored(ctx, m.deps.Pool, stored, projectID)
}

// Purge implements kernel.Storer.
func (m *Module) Purge(ctx context.Context, projectID, kind string, before time.Time) (int64, error) {
	return partition.Purge(ctx, m.deps.Pool, stored, projectID, kind, before)
}
