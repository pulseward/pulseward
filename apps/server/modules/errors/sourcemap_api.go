// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Dashboard API for uploaded source maps (types.ts mirrors it):
//
//	GET    /sourcemaps       -> {bundles: ArtifactBundle[], quota, used}  (the 100 newest)  errors.settings.manage
//	DELETE /sourcemaps/{id}  -> 204, audit errors.artifact_bundle.deleted                   errors.settings.manage

type ArtifactBundle struct {
	ID         string    `json:"id"`
	BundleID   string    `json:"bundleId"` // the manifest's debug_id
	Release    string    `json:"release"`
	Dist       string    `json:"dist"`
	Size       int64     `json:"size"` // uploaded bytes
	Files      int64     `json:"files"`
	SourceMaps int64     `json:"sourceMaps"`
	DebugIDs   int64     `json:"debugIds"`
	CreatedAt  time.Time `json:"createdAt"`
	LastUsedAt time.Time `json:"lastUsedAt"`
}

var errBundleNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Bundle not found.")

func (m *Module) registerSourcemapAPI(r *kernel.Router) {
	const settings = "errors.settings.manage"
	r.Project("GET", "/sourcemaps", settings, m.listBundles)
	r.Project("DELETE", "/sourcemaps/{id}", settings, m.deleteBundle)
}

func (m *Module) listBundles(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT b.id::text, b.bundle_id, b.release, b.dist, b.size,
			count(f.id), count(f.id) FILTER (WHERE f.type = 'source_map'), count(DISTINCT f.debug_id), b.created_at, b.last_used_at
		FROM errors.artifact_bundles b LEFT JOIN errors.artifact_files f ON f.bundle_id = b.id
		WHERE b.project_id = $1 GROUP BY b.id ORDER BY b.created_at DESC LIMIT 100`, p.ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ArtifactBundle])
	if err != nil {
		return fmt.Errorf("list bundles: %w", err)
	}
	used, err := m.usage(ctx, p.ID)
	if err != nil {
		return err
	}
	if list == nil {
		list = []ArtifactBundle{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"bundles": list, "quota": projectQuota, "used": used})
	return nil
}

func (m *Module) deleteBundle(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	id := r.PathValue("id")
	if debugID(id) != id { // not a UUID
		return errBundleNotFound
	}
	var release string
	err := m.deps.Pool.QueryRow(ctx, `DELETE FROM errors.artifact_bundles WHERE id = $1 AND project_id = $2 RETURNING release`,
		id, p.ID).Scan(&release)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errBundleNotFound
	}
	if err != nil {
		return fmt.Errorf("delete bundle: %w", err)
	}
	maps.dropProject(p.ID)
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.artifact_bundle.deleted", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "artifact_bundle", TargetID: id, Meta: map[string]any{"release": release}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
