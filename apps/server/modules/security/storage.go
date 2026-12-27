// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// ofFindings limits a finding's evidence and comments to the project's findings ($1), by their index.
const ofFindings = "finding_id IN (SELECT id FROM security.findings WHERE project_id = $1)"

// stored is what Security keeps per project, for kernel.Storer (core/usage's project page).
var stored = []partition.Data{
	{Stored: kernel.Stored{Kind: "events", Label: "Events", Note: "Findings stay."}, Table: "security.events", Scope: "project_id = $1::uuid",
		Set: &partition.Set{Schema: "security", Tables: []string{"events"}}},
	{Stored: kernel.Stored{Kind: "findings", Label: "Findings", Note: "With their comments and history."},
		Table: "security.findings", Scope: "project_id = $1", Time: "last_seen", Batch: 1000,
		With: []partition.Rows{{Table: "security.finding_events", Scope: ofFindings},
			{Table: "security.finding_comments", Scope: ofFindings}}},
}

// Stored implements kernel.Storer.
func (m *Module) Stored(ctx context.Context, projectID string) ([]kernel.Stored, error) {
	return partition.Stored(ctx, m.deps.Pool, stored, projectID)
}

// Purge implements kernel.Storer.
func (m *Module) Purge(ctx context.Context, projectID, kind string, before time.Time) (int64, error) {
	return partition.Purge(ctx, m.deps.Pool, stored, projectID, kind, before)
}
