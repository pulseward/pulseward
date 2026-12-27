// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/partition"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// ofIssues limits an issue's side tables to the issues of the project ($1).
const ofIssues = "issue_id IN (SELECT id FROM errors.issues WHERE project_id = $1)"

// stored is what Errors keeps per project, for kernel.Storer (core/usage's project page).
var stored = []partition.Data{
	{Stored: kernel.Stored{Kind: "issues", Label: "Issues", Note: "With all their events, comments and activity."},
		Table: "errors.issues", Scope: "project_id = $1", Time: "last_seen", Batch: 100,
		With: []partition.Rows{{Table: "errors.issue_users", Scope: ofIssues}, {Table: "errors.issue_environments", Scope: ofIssues},
			{Table: "errors.issue_activity", Scope: ofIssues}, {Table: "errors.issue_links", Scope: ofIssues},
			{Table: "errors.issue_comments", Scope: "project_id = $1"}, {Table: "errors.issue_aliases", Scope: "project_id = $1"}}},
	{Stored: kernel.Stored{Kind: "events", Label: "Events", Note: "Issues stay; their event counts are not lowered."},
		Table: "errors.events", Scope: "project_id = $1", Time: "received_at"}, // like the retention: SDK clocks may be off
	{Stored: kernel.Stored{Kind: "releases", Label: "Releases", Note: "With their commits, deploys and session counts."},
		Table: "errors.releases", Scope: "project_id = $1", Time: "last_seen",
		With: []partition.Rows{{Table: "errors.release_commits", Scope: "project_id = $1"}, {Table: "errors.release_commit_files", Scope: "project_id = $1"},
			{Table: "errors.release_deploys", Scope: "project_id = $1"}, {Table: "errors.release_sessions", Scope: "project_id = $1"}}},
	{Stored: kernel.Stored{Kind: "feedback", Label: "User feedback", Note: "With screenshots."},
		Table: "errors.user_reports", Scope: "project_id = $1", Time: "created_at"},
	{Stored: kernel.Stored{Kind: "sourcemaps", Label: "Source map bundles", Note: "With their files. Stack traces of new events stay minified until new source maps are uploaded."},
		Table: "errors.artifact_bundles", Scope: "project_id = $1", Time: "created_at", Batch: 100, After: maps.dropProject,
		With: []partition.Rows{{Table: "errors.artifact_files", Scope: "project_id = $1"}, {Table: "errors.upload_chunks", Scope: "project_id = $1"}}},
}

// before runs ahead of a kind's purge, in batches: the events of the issues to delete (a cascade
// would delete all of them in one statement) and the pending chunks of source map uploads (they
// count against the storage limit too).
var before = map[string]partition.Data{
	"issues":     {Table: "errors.events", Scope: "issue_id IN (SELECT id FROM errors.issues WHERE project_id = $1 AND last_seen < $2)"},
	"sourcemaps": {Table: "errors.upload_chunks", Scope: "project_id = $1", Time: "created_at"},
}

// Stored implements kernel.Storer.
func (m *Module) Stored(ctx context.Context, projectID string) ([]kernel.Stored, error) {
	return partition.Stored(ctx, m.deps.Pool, stored, projectID)
}

// Purge implements kernel.Storer.
func (m *Module) Purge(ctx context.Context, projectID, kind string, cutoff time.Time) (int64, error) {
	if b, ok := before[kind]; ok {
		if _, err := partition.Purge(ctx, m.deps.Pool, []partition.Data{b}, projectID, b.Kind, cutoff); err != nil {
			return 0, err
		}
	}
	return partition.Purge(ctx, m.deps.Pool, stored, projectID, kind, cutoff)
}
