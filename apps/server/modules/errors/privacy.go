// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/redact"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Privacy rules per project (errors.redaction), applied at ingest on top of the default scrubbing
// (scrub.go), so what they match never reaches the database: dropKeys are field names whose value
// is replaced with [Filtered] wherever scrub looks (case-insensitive, exact or globs with *), mask
// the built-in masks of internal/redact, which also cover messages, exception values, breadcrumb
// messages, the transaction and feedback comments. The issue's fingerprint is computed before, so
// changing the rules never splits issues.
//
//	GET /redaction                    -> Redaction                                     errors.settings.manage
//	PUT /redaction {dropKeys, mask}   -> Redaction, audit errors.redaction.updated     errors.settings.manage

// Redaction is a project's rules as the API returns them (types.ts mirrors it).
type Redaction struct {
	DropKeys []string `json:"dropKeys"`
	Mask     []string `json:"mask"`
	StoreIP  bool     `json:"storeIp"` // the instance setting (PULSEWARD_ERRORS_STORE_IP)
}

type projectScrubber struct {
	scrubber
	hideIP bool // the client IP is only used to locate the client, never stored
	at     time.Time
}

func newProjectScrubber(x Redaction) *projectScrubber {
	keys := make([]string, len(x.DropKeys))
	for i, k := range x.DropKeys {
		keys[i] = strings.ToLower(k)
	}
	s := scrubber{redact.New(keys, x.Mask)}
	return &projectScrubber{scrubber: s, hideIP: !storeIP.On() || slices.Contains(x.Mask, "ip") || s.drops("ip_address"), at: time.Now()}
}

// scrubberCache is like filterCache.
// ponytail: one entry per project that sent events, bounded by the project count.
var scrubberCache = struct {
	sync.Mutex
	m map[string]*projectScrubber
}{m: map[string]*projectScrubber{}}

func (m *Module) loadRedaction(ctx context.Context, projectID string) (Redaction, error) {
	x := Redaction{DropKeys: []string{}, Mask: []string{}, StoreIP: storeIP.On()}
	err := m.deps.Pool.QueryRow(ctx, `SELECT drop_keys, mask FROM errors.redaction WHERE project_id = $1`, projectID).Scan(&x.DropKeys, &x.Mask)
	if err != nil && !stderrors.Is(err, pgx.ErrNoRows) {
		return x, fmt.Errorf("load redaction: %w", err)
	}
	return x, nil
}

// projectScrubber fails the request rather than store an event without the project's rules.
func (m *Module) projectScrubber(ctx context.Context, projectID string) (*projectScrubber, error) {
	scrubberCache.Lock()
	s := scrubberCache.m[projectID]
	scrubberCache.Unlock()
	if s != nil && time.Since(s.at) < filterCacheTTL {
		return s, nil
	}
	x, err := m.loadRedaction(ctx, projectID)
	if err != nil {
		return nil, err
	}
	s = newProjectScrubber(x)
	scrubberCache.Lock()
	scrubberCache.m[projectID] = s
	scrubberCache.Unlock()
	return s, nil
}

func (m *Module) registerRedaction(r *kernel.Router) {
	r.Project("GET", "/redaction", "errors.settings.manage", m.getRedaction)
	r.Project("PUT", "/redaction", "errors.settings.manage", m.putRedaction)
}

func (m *Module) getRedaction(w http.ResponseWriter, r *http.Request) error {
	x, err := m.loadRedaction(r.Context(), kernel.ProjectFrom(r.Context()).ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, x)
	return nil
}

func (m *Module) putRedaction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	var in struct {
		DropKeys []string `json:"dropKeys"`
		Mask     []string `json:"mask"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	keys, mask, bad := redact.Validate(in.DropKeys, in.Mask)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.redaction (project_id, drop_keys, mask) VALUES ($1, $2, $3)
		ON CONFLICT (project_id) DO UPDATE SET drop_keys = $2, mask = $3, updated_at = now()`, p.ID, keys, mask); err != nil {
		return fmt.Errorf("save redaction: %w", err)
	}
	scrubberCache.Lock()
	delete(scrubberCache.m, p.ID)
	scrubberCache.Unlock()
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.redaction.updated", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "project",
		TargetID: p.ID, Meta: map[string]any{"dropKeys": keys, "mask": mask}})
	kernel.WriteJSON(w, http.StatusOK, Redaction{DropKeys: keys, Mask: mask, StoreIP: storeIP.On()})
	return nil
}
