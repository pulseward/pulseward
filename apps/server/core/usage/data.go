// SPDX-License-Identifier: AGPL-3.0-only

package usage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// A project's stored data: every module implementing kernel.Storer lists its kinds with row counts,
// and an admin deletes a kind, all of it or what is dated before a day (UTC).

// allTime is the cutoff that deletes everything, future-dated rows included.
var allTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

var errNoProject = kernel.Errorf(http.StatusNotFound, "not_found", "Project not found.")

// project resolves {project} (a slug) among the org's projects.
func (m *Module) project(ctx context.Context, slug string) (kernel.Project, error) {
	_, projects, err := m.orgs.OrgByID(ctx, kernel.OrgFrom(ctx).ID)
	if err != nil {
		return kernel.Project{}, err
	}
	for _, p := range projects {
		if p.Slug == slug {
			return p, nil
		}
	}
	return kernel.Project{}, errNoProject
}

// projectData: GET /orgs/{org}/usage/projects/{project} - the project's stored data per module.
func (m *Module) projectData(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := m.project(ctx, r.PathValue("project"))
	if err != nil {
		return err
	}
	type moduleJSON struct {
		ID    string          `json:"id"`
		Label string          `json:"label"`
		Kinds []kernel.Stored `json:"kinds"`
	}
	out := []moduleJSON{}
	for _, mod := range m.modules {
		s, ok := mod.(kernel.Storer)
		if !ok {
			continue
		}
		kinds, err := s.Stored(ctx, p.ID)
		if err != nil {
			return fmt.Errorf("%s stored: %w", mod.Info().ID, err)
		}
		out = append(out, moduleJSON{mod.Info().ID, mod.Info().Label, kinds})
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"project": projectJSON{p.ID, p.Slug, p.Name}, "modules": out})
	return nil
}

// purgeData: DELETE /orgs/{org}/usage/projects/{project}/{module}/{kind}?before=YYYY-MM-DD deletes
// that kind of the project's data, dated before the day (UTC) or all of it. Audited
// usage.data.deleted, also when it failed part way (what was deleted stays deleted).
func (m *Module) purgeData(w http.ResponseWriter, r *http.Request) error {
	// The delete runs to the end even if the client goes away, so the audit entry is complete.
	ctx := context.WithoutCancel(r.Context())
	before, cutoff := allTime, r.URL.Query().Get("before")
	if cutoff != "" {
		d, err := time.Parse(time.DateOnly, cutoff)
		if err != nil {
			return kernel.Invalid(map[string]string{"before": "must be a date (YYYY-MM-DD)"})
		}
		before = d
	}
	p, err := m.project(ctx, r.PathValue("project"))
	if err != nil {
		return err
	}
	var s kernel.Storer
	for _, mod := range m.modules {
		if mod.Info().ID == r.PathValue("module") {
			s, _ = mod.(kernel.Storer)
		}
	}
	if s == nil {
		return kernel.Errorf(http.StatusNotFound, "not_found", "No such data.")
	}
	kind := r.PathValue("kind")
	// A large purge can outlast a proxy's timeout; a retry then must not start a second one.
	lock := p.ID + "/" + r.PathValue("module") + "/" + kind
	if _, running := m.purging.LoadOrStore(lock, struct{}{}); running {
		return kernel.Errorf(http.StatusConflict, "purge_running", "This data is already being deleted. Reload the page in a moment to see the progress.")
	}
	defer m.purging.Delete(lock)
	n, err := s.Purge(ctx, p.ID, kind, before)
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "No such data.")
	}
	meta := map[string]any{"module": r.PathValue("module"), "kind": kind, "deleted": n}
	if cutoff != "" {
		meta["before"] = cutoff
	}
	if n > 0 || err == nil {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "usage.data.deleted", OrgID: p.OrgID, ProjectID: p.ID,
			TargetType: "project", TargetID: p.ID, Meta: meta})
	}
	if err != nil {
		return fmt.Errorf("purge %s %s: %w", r.PathValue("module"), kind, err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deleted": n})
	return nil
}
