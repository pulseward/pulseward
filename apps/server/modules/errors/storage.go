// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// stored is what Errors keeps per project, for kernel.Storer (core/usage's project page).
var stored = []partition.Data{
	{Stored: kernel.Stored{Kind: "issues", Label: "Issues", Note: "With all their events, comments and activity."},
		Table: "errors.issues", Scope: "project_id = $1", Time: "last_seen", Batch: 100},
	{Stored: kernel.Stored{Kind: "events", Label: "Events", Note: "Issues stay; their event counts are not lowered."},
		Table: "errors.events", Scope: "project_id = $1", Time: "timestamp"},
	{Stored: kernel.Stored{Kind: "releases", Label: "Releases", Note: "With their commits and deploys."},
		Table: "errors.releases", Scope: "project_id = $1", Time: "last_seen"},
	{Stored: kernel.Stored{Kind: "feedback", Label: "User feedback", Note: "With screenshots."},
		Table: "errors.user_reports", Scope: "project_id = $1", Time: "created_at"},
	{Stored: kernel.Stored{Kind: "sourcemaps", Label: "Source map bundles", Note: "With their files. Stack traces of new events stay minified until new source maps are uploaded."},
		Table: "errors.artifact_bundles", Scope: "project_id = $1", Time: "created_at", Batch: 100, After: maps.dropProject},
}

// Stored implements kernel.Storer.
func (m *Module) Stored(ctx context.Context, projectID string) ([]kernel.Stored, error) {
	return partition.Stored(ctx, m.deps.Pool, stored, projectID)
}

// Purge implements kernel.Storer.
func (m *Module) Purge(ctx context.Context, projectID, kind string, before time.Time) (int64, error) {
	return partition.Purge(ctx, m.deps.Pool, stored, projectID, kind, before)
}
