// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Auto-resolve per project (errors.auto_resolve, off by default): an unresolved issue without a new
// event for the project's number of days is resolved, like a user's plain Resolve: any later event
// is a regression. An issue whose status changed within that time (reopened by hand) is left alone.
//
//	GET /auto-resolve          -> {days} (0 = off)                                 errors.settings.manage
//	PUT /auto-resolve {days}   -> {days}, audit errors.auto_resolve.updated        errors.settings.manage

const (
	maxAutoResolveDays = 365
	autoResolveBatch   = 1000
)

// AutoResolve is the setting as the API returns it (types.ts mirrors it).
type AutoResolve struct {
	Days int `json:"days"`
}

func (m *Module) registerAutoResolve(r *kernel.Router) {
	r.Project("GET", "/auto-resolve", "errors.settings.manage", m.getAutoResolve)
	r.Project("PUT", "/auto-resolve", "errors.settings.manage", m.putAutoResolve)
}

func (m *Module) getAutoResolve(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var x AutoResolve
	err := m.deps.Pool.QueryRow(ctx, `SELECT days FROM errors.auto_resolve WHERE project_id = $1`, kernel.ProjectFrom(ctx).ID).Scan(&x.Days)
	if err != nil && !stderrors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("load auto-resolve: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, x)
	return nil
}

func (m *Module) putAutoResolve(w http.ResponseWriter, r *http.Request) error {
	var in AutoResolve
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Days < 0 || in.Days > maxAutoResolveDays {
		return kernel.Invalid(map[string]string{"days": fmt.Sprintf("must be between 1 and %d, or 0 for off", maxAutoResolveDays)})
	}
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	sql, a := `DELETE FROM errors.auto_resolve WHERE project_id = $1`, []any{p.ID}
	if in.Days > 0 {
		sql, a = `INSERT INTO errors.auto_resolve (project_id, days) VALUES ($1, $2)
			ON CONFLICT (project_id) DO UPDATE SET days = $2, updated_at = now()`, append(a, in.Days)
	}
	if _, err := m.deps.Pool.Exec(ctx, sql, a...); err != nil {
		return fmt.Errorf("save auto-resolve: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.auto_resolve.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"days": in.Days}})
	kernel.WriteJSON(w, http.StatusOK, in)
	return nil
}

// runAutoResolve resolves inactive issues every 10 minutes.
func (m *Module) runAutoResolve(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		if n, err := m.autoResolve(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("auto-resolve issues", "err", err)
		} else if n > 0 {
			m.deps.Log.Info("auto-resolved issues", "issues", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// autoResolve works in batches, so ingest never waits long for an issue's row lock; an issue an
// event has locked right now is not inactive and skipped.
func (m *Module) autoResolve(ctx context.Context) (total int64, err error) {
	for {
		var n int64
		if err := m.deps.Pool.QueryRow(ctx, `WITH c AS (
				SELECT i.id, a.days FROM errors.auto_resolve a JOIN errors.issues i ON i.project_id = a.project_id
				WHERE i.status = 'unresolved' AND i.last_seen < now() - make_interval(days => a.days)
					AND (i.status_changed_at IS NULL OR i.status_changed_at < now() - make_interval(days => a.days))
				LIMIT $1 FOR UPDATE OF i SKIP LOCKED),
			u AS (UPDATE errors.issues i SET status = 'resolved', status_changed_at = now(), status_changed_by = NULL,
				auto_reopened = false, `+clearStatusDetails+` FROM c WHERE i.id = c.id RETURNING i.id, c.days),
			h AS (INSERT INTO errors.issue_activity (issue_id, kind, data) SELECT id, 'resolved', jsonb_build_object('inactiveDays', days) FROM u)
			SELECT count(*) FROM u`, autoResolveBatch).Scan(&n); err != nil {
			return total, fmt.Errorf("auto-resolve: %w", err)
		}
		if total += n; n < autoResolveBatch {
			return total, nil
		}
	}
}
