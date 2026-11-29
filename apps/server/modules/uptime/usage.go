// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Usage (core/usage through kernel.Usage): monitors are a gauge with an optional per-org limit,
// checks run are recorded after each stored result (scheduler.go), and an org's shorter retention
// deletes its check results and pings hourly (orgRetention, from housekeeping).

const orgRetentionEvery = time.Hour

// checkMonitorQuota refuses a new monitor (create, clone, import) when the org reached its limit;
// extra = monitors an import dry run counts as created.
// Groups run no checks and do not count. ponytail: count then insert, so concurrent creates may
// overshoot by one each; a per-org lock if limits ever need to be exact.
func (m *Module) checkMonitorQuota(ctx context.Context, typ string, extra int64) error {
	if typ == "group" {
		return nil
	}
	org := kernel.OrgFrom(ctx)
	limit, ok, err := m.deps.Usage.Limit(ctx, org.ID, "uptime")
	if err != nil || !ok {
		return err
	}
	var n int64
	if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.monitors WHERE org_id = $1 AND type <> 'group'`, org.ID).Scan(&n); err != nil {
		return fmt.Errorf("count org monitors: %w", err)
	}
	if n+extra >= limit {
		return kernel.Errorf(http.StatusConflict, "quota_exceeded",
			"This organization can have at most %d monitors. Delete monitors, or ask the administrator of this Pulseward instance to raise the limit.", limit)
	}
	return nil
}

// Gauges implements kernel.Gauger: monitors (without groups) per project of org.
func (m *Module) Gauges(ctx context.Context, orgID string) (map[string]map[string]int64, error) {
	rows, err := m.deps.Pool.Query(ctx, `SELECT project_id::text, count(*) FROM uptime.monitors
		WHERE org_id = $1 AND type <> 'group' GROUP BY 1`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]int64{}
	for rows.Next() {
		var p string
		var n int64
		if err := rows.Scan(&p, &n); err != nil {
			return nil, err
		}
		out[p] = map[string]int64{"monitors": n}
	}
	return out, rows.Err()
}

// orgRetention deletes check results and pings of projects whose org keeps fewer days than
// PULSEWARD_UPTIME_RETENTION_DAYS (daily stats keep their 400 days, like with the global retention).
func (m *Module) orgRetention(ctx context.Context, now time.Time) error {
	rules, err := m.deps.Usage.Retention(ctx, "uptime", m.retention)
	if err != nil {
		return err
	}
	const ofProjects = `monitor_id IN (SELECT id FROM uptime.monitors WHERE project_id = ANY($1::uuid[]))`
	for _, r := range rules {
		cutoff := day(now).AddDate(0, 0, -r.Days)
		if _, err := checkResults.DeleteRows(ctx, m.deps.Pool, ofProjects, r.ProjectIDs, cutoff, 10000); err != nil {
			return err
		}
		if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.pings WHERE received_at < $2 AND `+ofProjects, r.ProjectIDs, cutoff); err != nil {
			return fmt.Errorf("org ping retention: %w", err)
		}
	}
	return nil
}
