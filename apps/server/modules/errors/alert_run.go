// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

const (
	alertTick = time.Minute
	// maxCount caps every aggregate count (volume, spike): counts stop at this many events.
	maxCount = 100000
	// remindBatch bounds the reminders one rule sends per tick.
	remindBatch = 20
)

// runAlerts moves legacy webhook targets into channels once, then evaluates the periodic triggers
// (volume, spike, reminder) every minute.
func (m *Module) runAlerts(ctx context.Context) {
	if m.projects == nil {
		return
	}
	m.migrateLegacyAlerts(ctx)
	t := time.NewTicker(alertTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := m.tickAlerts(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("periodic alerts", "err", err)
		}
	}
}

// tickAlerts evaluates every active rule with a periodic trigger once.
func (m *Module) tickAlerts(ctx context.Context) error {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE `+activeRules+`
		AND triggers @> ANY (ARRAY['[{"type":"volume"}]', '[{"type":"spike"}]', '[{"type":"reminder"}]']::jsonb[]) ORDER BY id`)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return fmt.Errorf("load periodic rules: %w", err)
	}
	for i := range rules {
		r := &rules[i]
		org, all, err := m.projects.OrgByID(ctx, *r.OrgID)
		if err != nil {
			m.deps.Log.Error("periodic alert org", "rule", r.ID, "err", err)
			continue
		}
		projs := ruleProjects(r, all)
		if len(projs) == 0 {
			continue
		}
		for _, t := range r.Triggers {
			fired, err := m.evalPeriodic(ctx, r, t, org, projs)
			if err != nil {
				m.deps.Log.Error("periodic alert", "rule", r.ID, "trigger", t.Type, "err", err)
				continue
			}
			m.deliver(context.WithoutCancel(ctx), fired) // claimed: a shutdown now must not lose the alert
		}
	}
	return nil
}

// ruleProjects is the rule's project filter applied to the org's projects.
func ruleProjects(r *alertRule, all []kernel.Project) []kernel.Project {
	if len(r.ProjectIDs) == 0 {
		return all
	}
	return slices.DeleteFunc(slices.Clone(all), func(p kernel.Project) bool { return !slices.Contains(r.ProjectIDs, p.ID) })
}

func ids(ps []kernel.Project) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.ID
	}
	return out
}

// countEvents counts events of non-ignored issues in projs with from < timestamp <= to matching f,
// stopping at limit.
func (m *Module) countEvents(ctx context.Context, projs []string, from, to time.Time, f *alertFilters, limit int) (int64, error) {
	a := args{projs, from, to, limit}
	var n int64
	err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
		WHERE e.project_id = ANY($1::uuid[]) AND e.timestamp > $2 AND e.timestamp <= $3 AND i.status <> 'ignored' AND `+f.sql(&a)+`
		LIMIT $4) x`, a...).Scan(&n)
	return n, err
}

func (m *Module) evalPeriodic(ctx context.Context, r *alertRule, t trigger, org kernel.Org, projs []kernel.Project) ([]firing, error) {
	now := time.Now()
	w := time.Duration(t.Minutes) * time.Minute
	cooling := r.LastFiredAt != nil && now.Sub(*r.LastFiredAt) < time.Duration(r.RuleCooldown)*time.Minute ||
		now.Sub(r.TriggerFired[t.Type]) < w
	f := firing{rule: *r, trig: t, org: org, projs: projs}
	if len(projs) == 1 {
		f.proj = &projs[0]
	}
	switch t.Type {
	case trigVolume:
		if cooling {
			return nil, nil
		}
		n, err := m.countEvents(ctx, ids(projs), now.Add(-w), now, &r.Filters, t.Count+1)
		if err != nil || n <= int64(t.Count) {
			return nil, err
		}
		f.count = n
	case trigSpike:
		if cooling {
			return nil, nil
		}
		cur, err := m.countEvents(ctx, ids(projs), now.Add(-w), now, &r.Filters, maxCount)
		if err != nil || cur < int64(t.Count) {
			return nil, err
		}
		prev, err := m.countEvents(ctx, ids(projs), now.Add(-2*w), now.Add(-w), &r.Filters, maxCount)
		if err != nil || float64(cur) < t.Factor*float64(prev) {
			return nil, err
		}
		f.count, f.prev = cur, prev
	case trigReminder:
		return m.reminders(ctx, r, t, org, projs)
	default:
		return nil, nil
	}
	ok, err := claimRule(ctx, m.deps.Pool, r, t.Type, t.Minutes)
	if err != nil || !ok {
		return nil, err
	}
	now2 := time.Now()
	r.LastFiredAt = &now2
	return []firing{f}, nil
}

// reminders finds unresolved issues older than t.Hours with matching events in the last hour that
// were not reminded about within max(issue cooldown, t.Hours).
func (m *Module) reminders(ctx context.Context, r *alertRule, t trigger, org kernel.Org, projs []kernel.Project) ([]firing, error) {
	every := max(r.IssueCooldown, t.Hours*60)
	a := args{ids(projs), t.Hours, r.ID, every, remindBatch}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+issueInfoCols+` FROM errors.issues i
		WHERE i.project_id = ANY($1::uuid[]) AND i.status = 'unresolved'
			AND coalesce(i.status_changed_at, i.first_seen) < now() - make_interval(hours => $2)
			AND i.last_seen > now() - interval '1 hour'
			AND NOT EXISTS (SELECT 1 FROM errors.alert_state s WHERE s.rule_id = $3 AND s.issue_id = i.id
				AND s.fired_at > now() - make_interval(mins => $4))
			AND EXISTS (SELECT 1 FROM errors.events e WHERE e.issue_id = i.id AND e.timestamp > now() - interval '1 hour' AND `+r.Filters.sql(&a)+`)
		ORDER BY i.last_seen DESC LIMIT $5`, a...)
	issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issueInfo])
	if err != nil {
		return nil, fmt.Errorf("find reminders: %w", err)
	}
	var fired []firing
	for i := range issues {
		iss := &issues[i]
		pi := slices.IndexFunc(projs, func(p kernel.Project) bool { return p.ID == iss.ProjectID })
		ok, err := claimIssue(ctx, m.deps.Pool, r, iss.ID, every)
		if err != nil {
			return fired, err
		}
		if !ok {
			continue
		}
		fired = append(fired, firing{rule: *r, trig: t, issue: iss, org: org, proj: &projs[pi]})
	}
	return fired, nil
}

// migrateLegacyAlerts turns the webhook targets that rules stored themselves (before notification
// channels) into org channels named "<rule> (<host>)", links them and sets the rule's org. Runs at
// startup and is idempotent: a target leaves the rule only once its channel exists; targets that
// cannot be moved (no PULSEWARD_SECRET_KEY, a changed key) stay and the rule shows them as legacy.
func (m *Module) migrateLegacyAlerts(ctx context.Context) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, name, project_id::text, targets FROM errors.alert_rules
		WHERE org_id IS NULL OR targets <> '[]'`)
	type legacy struct {
		ID, Name  string
		ProjectID *string
		Targets   []legacyTarget
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[legacy])
	if err != nil {
		m.deps.Log.Error("legacy alerts", "err", err)
		return
	}
	imp, canImport := m.deps.Notify.(kernel.ChannelImporter)
	for _, r := range list {
		if r.ProjectID == nil {
			continue
		}
		org, _, err := m.projects.ProjectByID(ctx, *r.ProjectID)
		if err != nil {
			m.deps.Log.Error("legacy alert project", "rule", r.ID, "err", err)
			continue
		}
		var channels []string
		var kept []legacyTarget
		for _, t := range r.Targets {
			if !canImport {
				kept = append(kept, t)
				continue
			}
			u, err := openLegacy(t.URL)
			var id string
			if err == nil {
				id, err = imp.ImportWebhook(ctx, org, r.Name+" ("+t.Host+")", t.Type, u)
			}
			if err != nil {
				m.deps.Log.Warn("legacy alert target not migrated", "rule", r.ID, "type", t.Type, "err", err)
				kept = append(kept, t)
				continue
			}
			channels = append(channels, id)
		}
		if kept == nil {
			kept = []legacyTarget{}
		}
		keptJSON, _ := json.Marshal(kept)
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE errors.alert_rules SET org_id = $2, channel_ids = channel_ids || $3::uuid[], targets = $4
			WHERE id = $1`, r.ID, org.ID, channels, keptJSON); err != nil {
			m.deps.Log.Error("legacy alert", "rule", r.ID, "err", err)
			continue
		}
		m.deps.Log.Info("legacy alert migrated", "rule", r.ID, "channels", len(channels), "kept", len(kept))
	}
}

// --- dry run ---

type dryRunResult struct {
	Type  string `json:"type"`
	Fires int64  `json:"fires"`
	// Note explains the approximation, if any.
	Note string `json:"note,omitempty"`
}

var errTooMuchData = kernel.Errorf(http.StatusUnprocessableEntity, "dry_run_timeout", "Too many events to simulate this rule in time. Narrow its projects or filters.")

// dryRun estimates how often r would have fired in the last 24 hours, per trigger. Windowed
// triggers use fixed windows of max(window, cooldown), so the numbers are close, not exact. Bounded
// by a statement timeout: it is an admin action, not part of ingestion.
func (m *Module) dryRun(ctx context.Context, r *alertRule, projs []string) ([]dryRunResult, error) {
	tx, err := m.deps.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("dry run: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read-only
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '10s'`); err != nil {
		return nil, fmt.Errorf("dry run: %w", err)
	}
	since := time.Now().Add(-24 * time.Hour)
	var out []dryRunResult
	for _, t := range r.Triggers {
		a := args{projs, since}
		f := r.Filters.sql(&a)
		res := dryRunResult{Type: t.Type}
		bucket := func(minutes int) string { return a.add(float64(max(minutes, 1)*60)) + "::float8" }
		matching := `SELECT e.* FROM errors.events e JOIN errors.issues i ON i.id = e.issue_id
			WHERE e.project_id = ANY($1::uuid[]) AND e.timestamp > $2 AND ` + f
		var sql string
		switch t.Type {
		case trigNew, trigRegression:
			cond := "i.first_seen > $2 AND i.status <> 'ignored'"
			if t.Type == trigRegression {
				cond = "i.auto_reopened AND i.status_changed_at > $2"
				res.Note = "counts issues that regressed and are still open, at most once each"
			}
			sql = `SELECT count(*) FROM errors.issues i WHERE i.project_id = ANY($1::uuid[]) AND ` + cond + `
				AND EXISTS (SELECT 1 FROM errors.events e WHERE e.issue_id = i.id AND e.timestamp > $2 AND ` + f + `)`
		case trigFrequency, trigEscalating:
			status := "i.status <> 'ignored'"
			if t.Type == trigEscalating {
				status = "i.status = 'ignored'"
				res.Note = "counts ignored issues only"
			}
			b := bucket(max(t.Minutes, r.IssueCooldown))
			sql = `SELECT count(*) FROM (SELECT e.issue_id FROM (` + matching + ` AND ` + status + `) e
				GROUP BY e.issue_id, floor(extract(epoch FROM e.timestamp) / ` + b + `) HAVING count(*) > ` + a.add(t.Count) + `) x`
		case trigUsers:
			b := bucket(max(t.Minutes, r.IssueCooldown))
			sql = `SELECT count(*) FROM (SELECT e.issue_id FROM (` + matching + ` AND i.status <> 'ignored') e
				GROUP BY e.issue_id, floor(extract(epoch FROM e.timestamp) / ` + b + `) HAVING count(DISTINCT ` + userKeySQL + `) > ` + a.add(t.Count) + `) x`
		case trigNewRelease:
			sql = `SELECT count(*) FROM (SELECT DISTINCT e.project_id, e.issue_id, e.release FROM (` + matching + ` AND e.release <> '' AND i.status <> 'ignored') e) x
				WHERE NOT EXISTS (SELECT 1 FROM errors.events o WHERE o.project_id = x.project_id AND o.release = x.release
					AND o.issue_id = x.issue_id AND o.timestamp <= $2)`
		case trigVolume:
			b := bucket(max(t.Minutes, r.RuleCooldown))
			sql = `SELECT count(*) FROM (SELECT 1 FROM (` + matching + ` AND i.status <> 'ignored') e
				GROUP BY floor(extract(epoch FROM e.timestamp) / ` + b + `) HAVING count(*) > ` + a.add(t.Count) + `) x`
		case trigSpike:
			b := bucket(t.Minutes)
			sql = `SELECT count(*) FROM (SELECT n, CASE WHEN lag(k) OVER (ORDER BY k) = k - 1 THEN lag(n) OVER (ORDER BY k) ELSE 0 END AS p
				FROM (SELECT floor(extract(epoch FROM e.timestamp) / ` + b + `) AS k, count(*) AS n FROM (` + matching + ` AND i.status <> 'ignored') e GROUP BY 1) w) x
				WHERE n >= ` + a.add(t.Count) + ` AND n >= ` + a.add(t.Factor) + `::float8 * p`
			res.Note = "compares fixed windows"
		case trigFeedback:
			a = args{projs, since}
			sql = `SELECT count(*) FROM errors.user_reports WHERE project_id = ANY($1::uuid[]) AND created_at > $2`
			if r.RuleCooldown > 0 {
				res.Note = "counts every report; the rule cooldown sends fewer"
			}
		case trigReminder:
			sql = `SELECT count(*) FROM errors.issues i WHERE i.project_id = ANY($1::uuid[]) AND $2::timestamptz IS NOT NULL AND i.status = 'unresolved'
				AND coalesce(i.status_changed_at, i.first_seen) < now() - make_interval(hours => ` + a.add(t.Hours) + `)
				AND i.last_seen > now() - interval '1 hour'
				AND EXISTS (SELECT 1 FROM errors.events e WHERE e.issue_id = i.id AND e.timestamp > now() - interval '1 hour' AND ` + f + `)`
			res.Note = "issues that would get a reminder now"
		}
		if err := tx.QueryRow(ctx, sql, a...).Scan(&res.Fires); err != nil {
			var pgErr interface{ SQLState() string }
			if stderrors.As(err, &pgErr) && pgErr.SQLState() == "57014" { // query_canceled
				return nil, errTooMuchData
			}
			return nil, fmt.Errorf("dry run %s: %w", t.Type, err)
		}
		out = append(out, res)
	}
	return out, nil
}
