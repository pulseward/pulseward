// SPDX-License-Identifier: AGPL-3.0-only

package usage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// maxAdminOrgs caps the instance admin's org list.
// ponytail: no paging; add search and keyset paging when an instance hosts more orgs.
const maxAdminOrgs = 500

type row struct {
	Month     string `json:"month"` // YYYY-MM-DD, first day
	Module    string `json:"module"`
	Unit      string `json:"unit"`
	ProjectID string `json:"projectId"`
	Value     int64  `json:"value"`
}

type projectJSON struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// gauges asks every module implementing kernel.Gauger for org's current amounts.
func (m *Module) gauges(ctx context.Context, orgID string) ([]row, error) {
	var out []row
	for _, mod := range m.modules {
		g, ok := mod.(kernel.Gauger)
		if !ok {
			continue
		}
		byProject, err := g.Gauges(ctx, orgID)
		if err != nil {
			return nil, fmt.Errorf("%s gauges: %w", mod.Info().ID, err)
		}
		for project, units := range byProject {
			for unit, v := range units {
				out = append(out, row{Module: mod.Info().ID, Unit: unit, ProjectID: project, Value: v})
			}
		}
	}
	return out, nil
}

// used is what counts toward each quota now: this month's counters (uptime: the monitors gauge).
func (m *Module) used(ctx context.Context, orgID string, gauges []row) (map[string]int64, error) {
	out := map[string]int64{}
	for _, mod := range quotaModules {
		out[mod] = 0
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT module, sum(value)::bigint FROM usage.counters
		WHERE org_id = $1 AND month = $2 AND module <> 'uptime' GROUP BY module`, orgID, monthOf(time.Now()))
	var module string
	var v int64
	if _, err := pgx.ForEachRow(rows, []any{&module, &v}, func() error { out[module] = v; return nil }); err != nil {
		return nil, fmt.Errorf("usage used: %w", err)
	}
	for _, g := range gauges {
		if g.Module == "uptime" && g.Unit == "monitors" {
			out["uptime"] += g.Value
		}
	}
	return out, nil
}

func limitsJSON(ls map[string]limit) map[string]limit {
	out := map[string]limit{}
	for _, mod := range limitKeys {
		out[mod] = ls[mod]
	}
	return out
}

// orgUsage: GET /orgs/{org}/usage?months=N (1-13, default 6) - counters per month, module, unit
// and project, the current gauges, this month's quota usage and the org's limits.
func (m *Module) orgUsage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	org := kernel.OrgFrom(ctx)
	months := 6
	if s := r.URL.Query().Get("months"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 13 {
			return kernel.Invalid(map[string]string{"months": "must be a number from 1 to 13"})
		}
		months = n
	}
	now := monthOf(time.Now())
	rows, _ := m.deps.Pool.Query(ctx, `SELECT to_char(month, 'YYYY-MM-DD'), module, unit, project_id::text, value
		FROM usage.counters WHERE org_id = $1 AND month >= $2 ORDER BY month DESC, module, unit`, org.ID, now.AddDate(0, 1-months, 0))
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return fmt.Errorf("org usage: %w", err)
	}
	gauges, err := m.gauges(ctx, org.ID)
	if err != nil {
		return err
	}
	used, err := m.used(ctx, org.ID, gauges)
	if err != nil {
		return err
	}
	limits, err := m.loadLimits(ctx, org.ID)
	if err != nil {
		return err
	}
	_, projects, err := m.orgs.OrgByID(ctx, org.ID)
	if err != nil {
		return err
	}
	pj := make([]projectJSON, len(projects))
	for i, p := range projects {
		pj[i] = projectJSON{p.ID, p.Slug, p.Name}
	}
	if list == nil {
		list = []row{}
	}
	if gauges == nil {
		gauges = []row{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"month": now.Format(time.DateOnly), "rows": list, "gauges": gauges, "used": used,
		"limits": limitsJSON(limits[org.ID]), "projects": pj,
	})
	return nil
}

func requireInstanceAdmin(r *http.Request) error {
	if p, _ := kernel.PrincipalFrom(r.Context()); !p.InstanceAdmin {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Not found, or you have no access.")
	}
	return nil
}

// adminOrgs: GET /usage/admin/orgs - every org with this month's quota usage and its limits.
func (m *Module) adminOrgs(w http.ResponseWriter, r *http.Request) error {
	if err := requireInstanceAdmin(r); err != nil {
		return err
	}
	ctx := r.Context()
	list, err := m.orgs.Orgs(ctx)
	if err != nil {
		return err
	}
	truncated := len(list) > maxAdminOrgs
	list = list[:min(len(list), maxAdminOrgs)]
	limits, err := m.loadLimits(ctx, "")
	if err != nil {
		return err
	}
	type orgJSON struct {
		ID     string           `json:"id"`
		Slug   string           `json:"slug"`
		Name   string           `json:"name"`
		Used   map[string]int64 `json:"used"`
		Limits map[string]limit `json:"limits"`
	}
	out := make([]orgJSON, 0, len(list))
	for _, o := range list {
		gauges, err := m.gauges(ctx, o.ID)
		if err != nil {
			return err
		}
		used, err := m.used(ctx, o.ID, gauges)
		if err != nil {
			return err
		}
		out = append(out, orgJSON{o.ID, o.Slug, o.Name, used, limitsJSON(limits[o.ID])})
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"month": monthOf(time.Now()).Format(time.DateOnly), "orgs": out, "truncated": truncated})
	return nil
}

// maxRetentionDays bounds the retention field; the global retention caps it anyway.
const maxRetentionDays = 3650

// adminSaveLimits: PUT /usage/admin/orgs/{id}/limits {limits: {<module or errors.sourcemaps>: {quota, retentionDays}}}
// replaces the org's limits (a module left out or with both null is unlimited). Audited
// usage.limits.updated with the old and new values.
func (m *Module) adminSaveLimits(w http.ResponseWriter, r *http.Request) error {
	if err := requireInstanceAdmin(r); err != nil {
		return err
	}
	ctx := r.Context()
	var in struct {
		Limits map[string]limit `json:"limits"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	fields := map[string]string{}
	for mod, l := range in.Limits {
		if !slices.Contains(limitKeys, mod) {
			fields[mod] = "is not a product with limits"
			continue
		}
		if l.Quota != nil && *l.Quota < 0 {
			fields[mod+".quota"] = "must be 0 or more (empty = unlimited)"
		}
		if l.RetentionDays != nil && mod == sourceMaps {
			fields[mod+".retentionDays"] = "source maps have no retention here"
		} else if l.RetentionDays != nil && (*l.RetentionDays < 1 || *l.RetentionDays > maxRetentionDays) {
			fields[mod+".retentionDays"] = fmt.Sprintf("must be from 1 to %d days (empty = the instance's retention)", maxRetentionDays)
		}
	}
	if len(fields) > 0 {
		return kernel.Invalid(fields)
	}
	org, _, err := m.orgs.OrgByID(ctx, r.PathValue("id"))
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Organization not found.")
	}
	if err != nil {
		return err
	}
	before, err := m.loadLimits(ctx, org.ID)
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM usage.limits WHERE org_id = $1`, org.ID); err != nil {
			return err
		}
		for _, mod := range limitKeys {
			l := in.Limits[mod]
			if l.Quota == nil && l.RetentionDays == nil {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO usage.limits (org_id, module, quota, retention_days) VALUES ($1, $2, $3, $4)`,
				org.ID, mod, l.Quota, l.RetentionDays); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save usage limits: %w", err)
	}
	after := limitsJSON(in.Limits)
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "usage.limits.updated", OrgID: org.ID, TargetType: "org", TargetID: org.ID,
		Meta: map[string]any{"old": limitsJSON(before[org.ID]), "new": after}})
	if err := m.refresh(ctx); err != nil { // this instance at once; the others within flushEvery
		m.deps.Log.Error("usage refresh", "err", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"limits": after})
	return nil
}
