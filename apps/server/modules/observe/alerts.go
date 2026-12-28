// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Alerts on queries: a rule counts or aggregates the logs, spans or metric points of one project
// that match a list page's filters over the last window_minutes, every minute, and compares the
// value with a warning and/or a critical threshold. When the condition starts to hold it fires at
// the level the value reaches, again at most once per cooldown while it holds, escalates at once
// when it rises from warning to critical, and resolves when it stops (no data: see transition and
// noData): each notifies the rule's notification channels of the organization (kernel.Notifier;
// core/notify delivers). Every transition lands in observe.alert_history.
//
//	GET    /alerts (org-wide, observe.overview.view)              -> {rules: AlertRule[]}
//	GET    /alerts/{id}/history?cursor=&limit= (org-wide)         -> {entries: AlertHistory[], nextCursor}
//	POST   /projects/{project}/observe/alerts RuleInput            -> 201 {rule}  audit observe.alert_rule.created
//	PUT    /projects/{project}/observe/alerts/{id} RuleInput        -> {rule}      audit observe.alert_rule.updated
//	DELETE /projects/{project}/observe/alerts/{id}                  -> 204         audit observe.alert_rule.deleted
//	POST   /projects/{project}/observe/alerts/{id}/test             -> {rule} (evaluates now, sends a test notification)
//
// Changing rules needs observe.alerts.manage on the rule's project (Project routes: per-project
// configuration). Signals and aggregations: logs count; spans count|errors|error_rate|p95 (ms);
// metrics any aggregation of the metric (aggsFor). filters is the list page's query string
// (logs: q, severity, service, traceId, attr, env; spans: spanFilter, each span on its own:
// service, status, minDuration, q (span name contains), spanName, spanKind, attr, root, env; metrics:
// service, attr, env).
//
// groupBy (optional): service.name or an attribute key (metrics: one of the metric's attributes)
// evaluates every group, a value of that key, on its own (evaluateGroups): each group fires,
// escalates, resolves and cools down by itself (observe.alert_groups holds the groups not ok),
// notifications and history entries name their group, at most maxAlertGroups groups are evaluated
// (the groups not ok first, then those with the most matching rows or points; groupsOver counts
// the rest). A group missing from an evaluation counts 0 for counts (logs count, spans count and
// errors) and as no data otherwise; a group without data for a day resolves (notified, in the
// history) and is forgotten. The rule's state, level and lastValue summarize its groups (firing
// when one fires; the value of the group furthest beyond the thresholds).

const (
	alertEvery   = time.Minute
	alertTick    = 15 * time.Second
	alertBatchSz = 50
	alertWorkers = 4 // rules evaluated at once, each on one pool connection
	maxChannels  = 20
	// maxAlertGroups caps the groups a rule with groupBy evaluates (and notifies) per evaluation.
	maxAlertGroups = 50
	groupForget    = 24 * time.Hour // a group without data this long resolves and is deleted
	maxDedupKey    = 200            // longer group DedupKeys use a SHA-256 of the group value
)

var (
	spanAggs = []string{"count", "errors", "error_rate", "p95"}
	alertOps = []string{">", ">=", "<", "<="}
)

type AlertRule struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"-"`
	Project         string     `json:"project"`
	Org             string     `json:"-"`
	Name            string     `json:"name"`
	Enabled         bool       `json:"enabled"`
	Signal          string     `json:"signal"`
	Filters         string     `json:"filters"`
	Metric          string     `json:"metric"`
	Agg             string     `json:"agg"`
	Op              string     `json:"op"`
	Threshold       *float64   `json:"threshold"` // the warning level (null: critical only)
	WindowMinutes   int        `json:"windowMinutes"`
	CooldownMinutes int        `json:"cooldownMinutes"`
	NoData          string     `json:"noData"`   // without data (an aggregation over no rows): ok | alert | keep
	Channels        []string   `json:"channels"` // notification channel IDs (core/notify)
	OrgID           string     `json:"-"`
	State           string     `json:"state"` // ok | firing | no_data | error (the query failed: lastError; a rule firing or without data keeps its state)
	LastValue       *float64   `json:"lastValue"`
	LastError       string     `json:"lastError"`
	LastEvalAt      *time.Time `json:"lastEvalAt"`
	LastFiredAt     *time.Time `json:"lastFiredAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	Critical        *float64   `json:"critical"` // the critical level, beyond threshold in op's direction (null: warning only)
	Level           string     `json:"level"`    // firing: warning | critical, else ""
	FiredLevel      string     `json:"-"`        // the highest level notified since the rule started firing
	GroupBy         string     `json:"groupBy"`  // "" (one value) | service.name | an attribute key
	GroupsOver      int        `json:"groupsOver"`
	ForMinutes      int        `json:"forMinutes"`   // fires once the condition held this long (0 = at once)
	PendingSince    *time.Time `json:"pendingSince"` // the condition holds since then, not yet for ForMinutes (groupBy rules: the longest waiting group)
	// Groups are the groups not ok (groupBy rules), the most severe first.
	Groups []AlertGroup `json:"groups" db:"-"`
}

// AlertGroup is a group of a groupBy rule that is firing or without data.
type AlertGroup struct {
	Group       string     `json:"group"` // the group's value, "" when the attribute is missing
	State       string     `json:"state"` // firing | no_data
	Level       string     `json:"level"`
	Value       *float64   `json:"value"`
	LastFiredAt *time.Time `json:"lastFiredAt"`
}

const alertCols = `id::text, project_id::text, project_slug, org_slug, name, enabled, signal, filters, metric, agg, op, threshold, window_minutes, cooldown_minutes,
	no_data, channel_ids, org_id::text, state, last_value, last_error, last_eval_at, last_fired_at, created_at, updated_at, critical, level, fired_level, group_by, groups_over, for_minutes, pending_since`

// public is the rule as the API returns it.
func (r AlertRule) public() AlertRule {
	if r.Channels == nil {
		r.Channels = []string{}
	}
	if r.Groups == nil {
		r.Groups = []AlertGroup{}
	}
	return r
}

func (m *Module) registerAlerts(r *kernel.Router) {
	const view, manage = "observe.overview.view", "observe.alerts.manage"
	r.OrgWide("GET", "/alerts", view, m.read(m.listAlerts))
	r.OrgWide("GET", "/alerts/{id}/history", view, m.read(m.alertHistory))
	r.Project("POST", "/alerts", manage, m.saveAlert)
	r.Project("PUT", "/alerts/{id}", manage, m.saveAlert)
	r.Project("DELETE", "/alerts/{id}", manage, m.deleteAlert)
	r.Project("POST", "/alerts/{id}/test", manage, m.read(m.testAlert))
}

func (m *Module) listAlerts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, _ := m.db(ctx).Query(ctx, `SELECT `+alertCols+` FROM observe.alert_rules WHERE project_id = ANY($1::uuid[]) ORDER BY lower(name), id LIMIT 1000`,
		kernel.ProjectIDs(ctx))
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AlertRule])
	if err != nil {
		return fmt.Errorf("list alerts: %w", err)
	}
	groups, err := m.alertGroups(ctx, rules)
	if err != nil {
		return err
	}
	slugs := kernel.ProjectSlugs(ctx)
	out := make([]AlertRule, len(rules))
	for i, x := range rules {
		x.Project = slugs[x.ProjectID] // the current slug
		x.Groups = groups[x.ID]
		out[i] = x.public()
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": out})
	return nil
}

// alertGroups loads the groups not ok of rules, by rule ID, the most severe first.
func (m *Module) alertGroups(ctx context.Context, rules []AlertRule) (map[string][]AlertGroup, error) {
	var ids []string
	for _, r := range rules {
		if r.GroupBy != "" {
			ids = append(ids, r.ID)
		}
	}
	out := map[string][]AlertGroup{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, _ := m.db(ctx).Query(ctx, `SELECT rule_id::text, grp, state, level, last_value, last_fired_at FROM observe.alert_groups WHERE rule_id = ANY($1::uuid[]) AND state <> 'pending'
		ORDER BY rule_id, state, level = 'critical' DESC, grp LIMIT 100000`, ids)
	var id string
	var g AlertGroup
	if _, err := pgx.ForEachRow(rows, []any{&id, &g.Group, &g.State, &g.Level, &g.Value, &g.LastFiredAt}, func() error {
		out[id] = append(out[id], g)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("alert groups: %w", err)
	}
	return out, nil
}

type alertInput struct {
	Name            string   `json:"name"`
	Enabled         bool     `json:"enabled"`
	Signal          string   `json:"signal"`
	Filters         string   `json:"filters"`
	Metric          string   `json:"metric"`
	Agg             string   `json:"agg"`
	Op              string   `json:"op"`
	Threshold       *float64 `json:"threshold"` // the warning level
	Critical        *float64 `json:"critical"`
	WindowMinutes   int      `json:"windowMinutes"`
	CooldownMinutes int      `json:"cooldownMinutes"`
	NoData          string   `json:"noData"`
	Channels        []string `json:"channels"`
	GroupBy         string   `json:"groupBy"`
	ForMinutes      int      `json:"forMinutes"` // optional
}

func (m *Module) loadAlert(ctx context.Context, projectID, id string) (AlertRule, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+alertCols+` FROM observe.alert_rules WHERE project_id = $1 AND id::text = $2`, projectID, id)
	rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[AlertRule])
	if errors.Is(err, pgx.ErrNoRows) {
		return rule, kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")
	}
	return rule, err
}

func (m *Module) saveAlert(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	var in alertInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	id := r.PathValue("id")
	var old AlertRule
	if id != "" {
		var err error
		if old, err = m.loadAlert(ctx, proj.ID, id); err != nil {
			return err
		}
	}
	in.Name, in.Filters, in.Metric = strings.TrimSpace(in.Name), strings.TrimPrefix(strings.TrimSpace(in.Filters), "?"), strings.TrimSpace(in.Metric)
	in.GroupBy = strings.TrimSpace(in.GroupBy)
	if in.CooldownMinutes == 0 {
		in.CooldownMinutes = 30
	}
	bad := map[string]string{}
	if in.Name == "" || len(in.Name) > 100 || !validText(in.Name) {
		bad["name"] = "must be 1 to 100 characters"
	}
	switch in.Signal {
	case "logs":
		if in.Agg == "" {
			in.Agg = "count"
		}
		if in.Agg != "count" {
			bad["agg"] = "must be count for logs"
		}
	case "spans":
		if in.Agg == "" {
			in.Agg = "count"
		}
		if !slices.Contains(spanAggs, in.Agg) {
			bad["agg"] = "must be count, errors, error_rate or p95"
		}
	case "metrics":
		if in.Metric == "" {
			bad["metric"] = "is required"
		} else if !validText(in.Metric) {
			bad["metric"] = "must be UTF-8 text without NUL characters"
		}
		if in.Agg == "" {
			bad["agg"] = "is required"
		}
	default:
		bad["signal"] = "must be logs, spans or metrics"
	}
	switch in.NoData {
	case "":
		in.NoData = defaultNoData(in.Signal, in.Agg)
	case "ok", "alert", "keep":
	default:
		bad["noData"] = "must be ok, alert or keep"
	}
	if !slices.Contains(alertOps, in.Op) {
		bad["op"] = "must be >, >=, < or <="
	}
	for k, v := range map[string]*float64{"threshold": in.Threshold, "critical": in.Critical} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
			bad[k] = "must be a number"
		}
	}
	switch {
	case in.Threshold == nil && in.Critical == nil:
		bad["threshold"] = "set a warning or a critical threshold"
	case in.Threshold != nil && in.Critical != nil && bad["op"] == "" && !beyond(in.Op, *in.Critical, *in.Threshold):
		if in.Op == ">" || in.Op == ">=" {
			bad["critical"] = "must be above the warning threshold"
		} else {
			bad["critical"] = "must be below the warning threshold"
		}
	}
	if in.WindowMinutes < 1 || in.WindowMinutes > 1440 {
		bad["windowMinutes"] = "must be between 1 and 1440"
	}
	if in.ForMinutes < 0 || in.ForMinutes > 1440 {
		bad["forMinutes"] = "must be between 0 and 1440"
	}
	if in.CooldownMinutes < 1 || in.CooldownMinutes > 10080 {
		bad["cooldownMinutes"] = "must be between 1 and 10080"
	}
	if in.GroupBy != "" && in.GroupBy != "service.name" && (len(in.GroupBy) > maxFieldLen || !searchKeyRe.MatchString(in.GroupBy)) {
		bad["groupBy"] = fmt.Sprintf("must be service.name or an attribute key of at most %d characters (letters, digits, _ . - / @)", maxFieldLen)
	}
	if len(in.Filters) > 2000 {
		bad["filters"] = "is too long"
	} else if _, err := url.ParseQuery(in.Filters); err != nil {
		bad["filters"] = "must be a query string"
	}
	slices.Sort(in.Channels)
	in.Channels = slices.Compact(in.Channels)
	if len(in.Channels) == 0 || len(in.Channels) > maxChannels {
		bad["channels"] = fmt.Sprintf("pick 1 to %d notification channels", maxChannels)
	} else if unknown, err := m.deps.Notify.ValidChannels(ctx, kernel.OrgFrom(ctx), in.Channels); err != nil {
		return fmt.Errorf("validate channels: %w", err)
	} else if len(unknown) > 0 {
		bad["channels"] = "unknown channel " + strings.Join(unknown, ", ")
	}
	rule := AlertRule{ProjectID: proj.ID, Signal: in.Signal, Filters: in.Filters, Metric: in.Metric, Agg: in.Agg, WindowMinutes: in.WindowMinutes, GroupBy: in.GroupBy}
	if len(bad) == 0 && in.Signal == "metrics" && in.GroupBy != "" && in.GroupBy != "service.name" {
		// A metric that has not arrived yet takes any key; the catalog keeps at most 50 keys.
		list, err := m.catalog(ctx, []string{proj.ID}, map[string]string{}, in.Metric)
		if err != nil {
			return err
		}
		if len(list) > 0 && len(list[0].AttributeKeys) < 50 && !slices.Contains(list[0].AttributeKeys, in.GroupBy) {
			keys := append([]string{"service.name"}, list[0].AttributeKeys...)
			bad["groupBy"] = "must be one of " + strings.Join(keys, ", ") + " for " + in.Metric
		}
	}
	if len(bad) == 0 {
		// The filters must build a valid query (same validation as the list pages).
		if _, err := m.evaluate(ctx, rule, time.Now(), true); err != nil {
			var ae *kernel.APIError
			if !errors.As(err, &ae) {
				return err
			}
			for k, v := range ae.Fields {
				bad["filters"] = k + " " + v
			}
			if len(ae.Fields) == 0 {
				bad["metric"] = ae.Message
			}
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	// A changed condition (or disabling) starts over: state ok, no groups, evaluated on the next tick.
	// What was firing or without data resolves first, so external incidents close.
	reset := id != "" && (old.Signal != in.Signal || old.Filters != in.Filters || old.Metric != in.Metric || old.Agg != in.Agg ||
		old.Op != in.Op || !sameFloat(old.Threshold, in.Threshold) || !sameFloat(old.Critical, in.Critical) ||
		old.WindowMinutes != in.WindowMinutes || old.GroupBy != in.GroupBy || old.NoData != in.NoData || (old.Enabled && !in.Enabled))
	var saved AlertRule
	var resolved []clearedGroup
	now := time.Now()
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var rows pgx.Rows
		if id == "" {
			rows, _ = tx.Query(ctx, `INSERT INTO observe.alert_rules (project_id, name, enabled, signal, filters, metric, agg, op, threshold,
				window_minutes, cooldown_minutes, channel_ids, project_slug, org_slug, org_id, no_data, critical, group_by, for_minutes) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19) RETURNING `+alertCols,
				proj.ID, in.Name, in.Enabled, in.Signal, in.Filters, in.Metric, in.Agg, in.Op, in.Threshold, in.WindowMinutes, in.CooldownMinutes, in.Channels, proj.Slug, kernel.OrgFrom(ctx).Slug, proj.OrgID, in.NoData, in.Critical, in.GroupBy, in.ForMinutes)
		} else {
			if reset {
				var err error
				if resolved, err = m.resolveStates(ctx, tx, old, now); err != nil {
					return err
				}
			}
			rows, _ = tx.Query(ctx, `WITH g AS (DELETE FROM observe.alert_groups WHERE $19 AND rule_id::text = $2) UPDATE observe.alert_rules SET name = $3, enabled = $4, signal = $5, filters = $6, metric = $7, agg = $8,
				op = $9, threshold = $10, window_minutes = $11, cooldown_minutes = $12, channel_ids = $13, project_slug = $14, org_slug = $15, no_data = $16, critical = $17, group_by = $18,
				state = CASE WHEN $19 THEN 'ok' ELSE state END, last_error = CASE WHEN $19 THEN '' ELSE last_error END, last_eval_at = CASE WHEN $19 THEN NULL ELSE last_eval_at END,
				level = CASE WHEN $19 THEN '' ELSE level END, fired_level = CASE WHEN $19 THEN '' ELSE fired_level END, groups_over = CASE WHEN $19 THEN 0 ELSE groups_over END,
				for_minutes = $20, pending_since = CASE WHEN $19 THEN NULL ELSE pending_since END, updated_at = now() WHERE project_id = $1 AND id::text = $2 RETURNING `+alertCols,
				proj.ID, id, in.Name, in.Enabled, in.Signal, in.Filters, in.Metric, in.Agg, in.Op, in.Threshold, in.WindowMinutes, in.CooldownMinutes, in.Channels,
				proj.Slug, kernel.OrgFrom(ctx).Slug, in.NoData, in.Critical, in.GroupBy, reset, in.ForMinutes)
		}
		var err error
		saved, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[AlertRule])
		return err
	})
	if err != nil {
		return fmt.Errorf("save alert: %w", err)
	}
	m.notifyResolved(ctx, old, resolved, now)
	action, code := "observe.alert_rule.created", http.StatusCreated
	if id != "" {
		action, code = "observe.alert_rule.updated", http.StatusOK
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "alert_rule", TargetID: saved.ID,
		Meta: map[string]any{"name": saved.Name, "signal": saved.Signal, "op": saved.Op, "threshold": saved.Threshold, "critical": saved.Critical, "noData": saved.NoData, "channels": saved.Channels, "groupBy": saved.GroupBy, "forMinutes": saved.ForMinutes}})
	kernel.WriteJSON(w, code, map[string]any{"rule": saved.public()})
	return nil
}

func (m *Module) deleteAlert(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	rule, err := m.loadAlert(ctx, proj.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	// What was firing or without data resolves, so external incidents close (the history goes with the rule).
	var resolved []clearedGroup
	now := time.Now()
	if err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var err error
		if resolved, err = m.resolveStates(ctx, tx, rule, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM observe.alert_rules WHERE id = $1`, rule.ID)
		return err
	}); err != nil {
		return fmt.Errorf("delete alert: %w", err)
	}
	m.notifyResolved(ctx, rule, resolved, now)
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.alert_rule.deleted", OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "alert_rule",
		TargetID: rule.ID, Meta: map[string]any{"name": rule.Name}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func sameFloat(a, b *float64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// clearedGroup is a group (ungrouped rules: "") that was firing or without data.
type clearedGroup struct {
	group string
	value *float64
}

// resolveStates records a resolved history entry in tx for each group of rule (its condition as loaded
// before the change) that is firing or without data, and returns them for notifyResolved after the
// commit. It locks the rule first, like evaluateRule, and reads the state under that lock: an
// evaluation running meanwhile either is seen here or finds the rule changed.
func (m *Module) resolveStates(ctx context.Context, tx pgx.Tx, rule AlertRule, now time.Time) ([]clearedGroup, error) {
	var list []clearedGroup
	if err := tx.QueryRow(ctx, `SELECT state, last_value FROM observe.alert_rules WHERE id = $1 FOR UPDATE`, rule.ID).Scan(&rule.State, &rule.LastValue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil // deleted meanwhile
		}
		return nil, fmt.Errorf("lock alert rule: %w", err)
	}
	if rule.GroupBy == "" {
		if rule.State == "firing" || rule.State == "no_data" {
			list = append(list, clearedGroup{"", rule.LastValue})
		}
	} else {
		rows, _ := tx.Query(ctx, `SELECT grp, last_value FROM observe.alert_groups WHERE rule_id = $1 AND state IN ('firing', 'no_data') ORDER BY grp FOR UPDATE`, rule.ID)
		var c clearedGroup
		if _, err := pgx.ForEachRow(rows, []any{&c.group, &c.value}, func() error {
			list = append(list, c)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("alert groups: %w", err)
		}
	}
	for _, c := range list {
		if _, err := tx.Exec(ctx, `INSERT INTO observe.alert_history (rule_id, project_id, at, kind, level, value, threshold, grp) VALUES ($1, $2, $3, 'resolved', '', $4, NULL, $5)`,
			rule.ID, rule.ProjectID, now, c.value, c.group); err != nil {
			return nil, fmt.Errorf("alert history: %w", err)
		}
	}
	return list, nil
}

// notifyResolved sends alert.resolved for the groups resolveStates returned.
func (m *Module) notifyResolved(ctx context.Context, rule AlertRule, list []clearedGroup, now time.Time) {
	for _, c := range list {
		if err := m.notify(ctx, rule, "alert.resolved", "", c.group, c.value, now); err != nil {
			m.deps.Log.Error("observe alert notify", "rule", rule.ID, "err", err)
		}
	}
}

// testAlert evaluates the rule now (without changing its state) and sends a test notification.
func (m *Module) testAlert(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	rule, err := m.loadAlert(ctx, proj.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	now := time.Now()
	vals, _, err := m.evaluateGroups(ctx, rule, now, false)
	if err != nil {
		var ae *kernel.APIError
		if !errors.As(err, &ae) {
			return err
		}
	}
	group, v := worst(rule, vals)
	if err := m.notify(ctx, rule, "test", "", group, v, now); err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.alert_rule.tested", OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "alert_rule", TargetID: rule.ID})
	rule.LastValue = v
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rule": rule.public()})
	return nil
}

// evaluate computes the value of a rule without groupBy over [now-window, now). A count without
// matches is 0; an aggregation without data is nil. dryRun only validates (no database access for
// logs/spans).
func (m *Module) evaluate(ctx context.Context, rule AlertRule, now time.Time, dryRun bool) (*float64, error) {
	rule.GroupBy = ""
	vals, _, err := m.evaluateGroups(ctx, rule, now, dryRun)
	return vals[""], err
}

// evaluateGroups computes the rule's value per group of rule.GroupBy (without: the one group ""):
// the stored groups not ok first (so a cut never resolves them), then those with the most rows or
// points, at most max(maxAlertGroups, stored groups); and the number of groups there were. Groups
// without matches are missing (a count of 0 or no data, see evaluateGrouped).
func (m *Module) evaluateGroups(ctx context.Context, rule AlertRule, now time.Time, dryRun bool) (map[string]*float64, int, error) {
	var keep []string
	if rule.GroupBy != "" && !dryRun {
		rows, _ := m.db(ctx).Query(ctx, `SELECT grp FROM observe.alert_groups WHERE rule_id = $1`, rule.ID)
		var err error
		if keep, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return nil, 0, fmt.Errorf("alert groups: %w", err)
		}
	}
	limit := max(maxAlertGroups, len(keep))
	qs, _ := url.ParseQuery(rule.Filters)
	window := time.Duration(rule.WindowMinutes) * time.Minute
	q := &query{qs: qs, projects: []string{rule.ProjectID}, slugs: map[string]string{rule.ProjectID: rule.Project}, env: qs.Get("env"),
		from: now.Add(-window), to: now, step: window, groups: allGroups, noEx: true, bad: badText(qs)}
	q.origin = q.from
	if err := q.err(); err != nil {
		return nil, 0, err
	}
	var a args
	var from, expr string
	switch rule.Signal {
	case "logs":
		from, expr = "FROM observe.logs t WHERE "+q.logFilter(&a), "count(*)::float8"
	case "spans":
		from = "FROM observe.spans t WHERE " + q.spanFilter(&a)
		expr = map[string]string{
			"count": "count(*)::float8", "errors": "(count(*) FILTER (WHERE t.status_code = 2))::float8",
			"error_rate": "(count(*) FILTER (WHERE t.status_code = 2))::float8 / NULLIF(count(*), 0)",
			"p95":        "percentile_cont(0.95) WITHIN GROUP (ORDER BY t.duration_ns) / 1e6",
		}[rule.Agg]
	case "metrics":
		if dryRun {
			list, err := m.catalog(ctx, q.projects, q.slugs, rule.Metric)
			if err != nil || len(list) == 0 {
				return nil, 0, err // a metric that has not arrived yet is allowed
			}
			if !slices.Contains(aggsFor(list[0]), rule.Agg) {
				return nil, 0, kernel.Errorf(http.StatusUnprocessableEntity, "invalid", "Aggregation %s is not available for %s: use one of %s.", rule.Agg, rule.Metric, strings.Join(aggsFor(list[0]), ", "))
			}
			return nil, 0, nil
		}
		list, err := m.catalog(ctx, q.projects, q.slugs, rule.Metric)
		if err != nil || len(list) == 0 {
			return nil, 0, err
		}
		s, err := m.metricSeries(ctx, q, list[0], rule.Agg, rule.GroupBy, qs.Get("service"), qs["attr"])
		if err != nil {
			return nil, 0, err
		}
		vals := map[string]*float64{}
		for _, kept := range []bool{true, false} {
			for _, x := range s.Series {
				if g := deref(x.Group); len(vals) < limit && len(x.Points) > 0 && slices.Contains(keep, g) == kept {
					vals[g] = x.Points[0].Value
				}
			}
		}
		return vals, len(s.Series), nil
	}
	if rule.GroupBy == "" {
		if err := q.err(); err != nil || dryRun {
			return nil, 0, err
		}
		var v *float64
		if err := m.db(ctx).QueryRow(ctx, "SELECT "+expr+" "+from, a...).Scan(&v); err != nil {
			return nil, 0, fmt.Errorf("evaluate alert: %w", err)
		}
		return map[string]*float64{"": v}, 1, nil
	}
	group := "t.service"
	if rule.GroupBy != "service.name" {
		k := a.add(rule.GroupBy)
		from = strings.Replace(from, " t WHERE ", " t"+withResource+" WHERE ", 1)
		group = "COALESCE(t.attributes->>" + k + ", r.resource->>" + k + ")"
	}
	if err := q.err(); err != nil || dryRun {
		return nil, 0, err
	}
	rows, _ := m.db(ctx).Query(ctx, "SELECT g, v, total FROM (SELECT COALESCE(left("+group+", 200), '') AS g, "+expr+" AS v, count(*) AS n, (count(*) OVER ())::int AS total "+from+
		" GROUP BY 1) s ORDER BY g = ANY("+a.add(keep)+"::text[]) DESC, n DESC, g LIMIT "+strconv.Itoa(limit), a...)
	vals := map[string]*float64{}
	total := 0
	var g string
	var v *float64
	if _, err := pgx.ForEachRow(rows, []any{&g, &v, &total}, func() error {
		vals[g] = v
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("evaluate alert groups: %w", err)
	}
	return vals, total, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// worst is the group whose value lies furthest beyond the thresholds in op's direction (the
// highest level first), and its value; "" and nil without values.
func worst(rule AlertRule, vals map[string]*float64) (string, *float64) {
	var group string
	var best *float64
	rank := map[string]int{"": 0, "warning": 1, "critical": 2}
	for _, g := range slices.Sorted(maps.Keys(vals)) {
		v := vals[g]
		if v == nil {
			continue
		}
		if best == nil || rank[levelOf(rule, *v)] > rank[levelOf(rule, *best)] ||
			(rank[levelOf(rule, *v)] == rank[levelOf(rule, *best)] && holds(rule.Op, *v, *best) && *v != *best) {
			group, best = g, v
		}
	}
	return group, best
}

// defaultNoData: counts are never without data (0); aggregations that can be (metrics, a span
// error rate or p95 without spans) keep their last state rather than resolve because a sender stopped.
func defaultNoData(signal, agg string) string {
	if signal == "metrics" || agg == "error_rate" || agg == "p95" {
		return "keep"
	}
	return "ok"
}

// beyond: critical lies past warning in op's direction.
func beyond(op string, critical, warning float64) bool {
	if op == ">" || op == ">=" {
		return critical > warning
	}
	return critical < warning
}

// levelOf is the level value v reaches: critical, warning or "" (the condition does not hold).
func levelOf(rule AlertRule, v float64) string {
	if rule.Critical != nil && holds(rule.Op, v, *rule.Critical) {
		return "critical"
	}
	if rule.Threshold != nil && holds(rule.Op, v, *rule.Threshold) {
		return "warning"
	}
	return ""
}

// thresholdOf is the threshold of level; any other level gets the lowest set one.
func thresholdOf(rule AlertRule, level string) *float64 {
	if level == "critical" || rule.Threshold == nil {
		return rule.Critical
	}
	return rule.Threshold
}

func holds(op string, v, threshold float64) bool {
	switch op {
	case ">":
		return v > threshold
	case ">=":
		return v >= threshold
	case "<":
		return v < threshold
	}
	return v <= threshold
}

// runAlerts evaluates due rules every alertTick; each rule at most once per alertEvery.
func (m *Module) runAlerts(ctx context.Context) {
	t := time.NewTicker(alertTick)
	defer t.Stop()
	var pruned time.Time
	for {
		now := time.Now()
		if err := m.evaluateDue(ctx, now); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe alerts", "err", err)
		}
		if now.Sub(pruned) >= time.Hour {
			pruned = now
			if err := m.pruneAlertHistory(ctx, now); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("observe alert history prune", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// evaluateDue claims due rules (the claim sets last_eval_at, so several instances never evaluate
// the same rule twice) and evaluates them, alertWorkers at a time so that a few slow rules do not
// hold up the others, each over the window that ends when its turn comes.
func (m *Module) evaluateDue(ctx context.Context, now time.Time) error {
	start := time.Now()
	var g errgroup.Group
	g.SetLimit(alertWorkers)
	defer g.Wait() //nolint:errcheck // evaluateRule logs its errors
	for {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE observe.alert_rules r SET last_eval_at = $1
			FROM (SELECT id FROM observe.alert_rules WHERE enabled AND (last_eval_at IS NULL OR last_eval_at <= $2)
				ORDER BY last_eval_at NULLS FIRST LIMIT $3 FOR UPDATE SKIP LOCKED) d
			WHERE r.id = d.id RETURNING `+strings.ReplaceAll(alertCols, "id::text, project_id::text,", "r.id::text, r.project_id::text,"),
			now, now.Add(-alertEvery+time.Second), alertBatchSz)
		rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AlertRule])
		if err != nil {
			return fmt.Errorf("claim alert rules: %w", err)
		}
		for _, rule := range rules {
			g.Go(func() error {
				m.evaluateRule(ctx, rule, now.Add(time.Since(start)))
				return nil
			})
		}
		if len(rules) < alertBatchSz || ctx.Err() != nil {
			return nil
		}
	}
}

// errRuleChanged: the rule was edited, disabled or deleted since it was claimed; its evaluation
// must not write state or notify.
var errRuleChanged = errors.New("alert rule changed")

// lockUnchanged locks the rule's row in tx, or answers errRuleChanged.
func lockUnchanged(ctx context.Context, tx pgx.Tx, rule AlertRule) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM observe.alert_rules WHERE id = $1 AND enabled AND updated_at = $2 FOR UPDATE`, rule.ID, rule.UpdatedAt).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errRuleChanged
	}
	return err
}

// alertLag is how far before now the window of a log or span rule ends: exporters send in batches,
// and what arrives after an evaluation would lie before the next one's window. A span counts by its
// start time, so one longer than the window plus this never counts.
var alertLag = 30 * time.Second

func (m *Module) evaluateRule(ctx context.Context, rule AlertRule, now time.Time) {
	ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
	end := now
	if rule.Signal != "metrics" {
		end = now.Add(-alertLag)
	}
	vals, total, err := m.evaluateGroups(ectx, rule, end, false)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.deps.Log.Warn("observe alert evaluation", "rule", rule.ID, "err", err)
			// A rule firing or without data stays there: from error it could not resolve what it notified.
			_, _ = m.deps.Pool.Exec(ctx, `UPDATE observe.alert_rules SET state = CASE WHEN state IN ('firing', 'no_data') THEN state ELSE 'error' END, last_error = $2
				WHERE id = $1 AND enabled AND updated_at = $3`, rule.ID, clean(err.Error(), 300), rule.UpdatedAt)
		}
		return
	}
	if rule.GroupBy != "" {
		m.evaluateGrouped(ctx, rule, vals, total, now)
		return
	}
	v := vals[""]
	state, level, event, pending := transition(rule, v, now)
	fired, firedLevel := firedAfter(rule, state, level, event, now)
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if err := lockUnchanged(ctx, tx, rule); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE observe.alert_rules SET state = $2, last_value = $3, last_error = '', last_fired_at = $4, level = $5, fired_level = $6, pending_since = $7 WHERE id = $1`,
			rule.ID, state, v, fired, level, firedLevel, pending); err != nil {
			return err
		}
		kind := historyKind(rule, state, level)
		if kind == "" {
			return nil
		}
		var threshold *float64
		if level != "" {
			threshold = thresholdOf(rule, level)
		}
		_, err := tx.Exec(ctx, `INSERT INTO observe.alert_history (rule_id, project_id, at, kind, level, value, threshold) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			rule.ID, rule.ProjectID, now, kind, level, v, threshold)
		return err
	})
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, errRuleChanged) {
			m.deps.Log.Error("observe alert state", "rule", rule.ID, "err", err)
		}
		return
	}
	if event != "" {
		if err := m.notify(ctx, rule, event, level, "", v, now); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe alert notify", "rule", rule.ID, "err", err)
		}
	}
}

// firedAfter is the rule's last_fired_at and fired_level after the transition to state and level
// that notifies event.
func firedAfter(rule AlertRule, state, level, event string, now time.Time) (*time.Time, string) {
	fired := rule.LastFiredAt
	if event == "alert.firing" || event == "alert.escalated" || event == "alert.no_data" {
		fired = &now
	}
	firedLevel := rule.FiredLevel
	switch {
	case state != "firing" || rule.State != "firing":
		firedLevel = level // a new firing notified its level; out of firing ""
	case event != "" && level == "critical":
		firedLevel = level
	}
	return fired, firedLevel
}

// evaluateGrouped moves each group of a groupBy rule (the evaluated ones in vals and the stored
// ones not ok) through transition on its own state, stores the groups not ok, records their
// transitions, summarizes them in the rule's state and notifies after the commit. total is the
// number of groups the evaluation found (beyond maxAlertGroups only counted).
func (m *Module) evaluateGrouped(ctx context.Context, rule AlertRule, vals map[string]*float64, total int, now time.Time) {
	// Counts are never without data: a group without matches counts 0.
	counts := rule.Signal == "logs" || (rule.Signal == "spans" && (rule.Agg == "count" || rule.Agg == "errors"))
	type note struct {
		event, level, group string
		v                   *float64
	}
	var notes []note
	over := max(total-len(vals), 0)
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if err := lockUnchanged(ctx, tx, rule); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `SELECT grp, state, level, fired_level, last_value, last_fired_at, seen_at, pending_since FROM observe.alert_groups WHERE rule_id = $1 FOR UPDATE`, rule.ID)
		stored := map[string]AlertRule{}
		seenAt := map[string]time.Time{}
		var g, state, level, firedLevel string
		var last *float64
		var firedAt, since *time.Time
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&g, &state, &level, &firedLevel, &last, &firedAt, &at, &since}, func() error {
			gr := rule
			gr.State, gr.Level, gr.FiredLevel, gr.LastValue, gr.LastFiredAt = state, level, firedLevel, last, firedAt
			if gr.PendingSince = since; state == "pending" {
				gr.State = "ok"
			}
			stored[g], seenAt[g] = gr, at
			return nil
		}); err != nil {
			return err
		}
		all := map[string]*float64{} // every group's value now, for the rule's summary
		sum := rule
		sum.State, sum.Level, sum.FiredLevel, sum.PendingSince = "ok", "", "", nil
		rank := map[string]int{"": 0, "warning": 1, "critical": 2}
		names := slices.Collect(maps.Keys(vals))
		for k := range stored {
			if _, ok := vals[k]; !ok {
				names = append(names, k)
			}
		}
		slices.Sort(names)
		for _, g := range names {
			gr, ok := stored[g]
			if !ok {
				gr = rule
				gr.State, gr.Level, gr.FiredLevel, gr.LastFiredAt, gr.PendingSince = "ok", "", "", nil, nil
			}
			v, seen := vals[g]
			if !seen && counts {
				zero := 0.0
				v, seen = &zero, true
			}
			all[g] = v
			state, level, event, pending := transition(gr, v, now)
			if !seen && ok && seenAt[g].Before(now.Add(-groupForget)) {
				state, level, event, pending = "ok", "", "", nil // forgotten: resolved without data
				if gr.State != "ok" {
					event = "alert.resolved"
				}
			}
			fired, firedLevel := firedAfter(gr, state, level, event, now)
			if kind := historyKind(gr, state, level); kind != "" {
				var threshold *float64
				if level != "" {
					threshold = thresholdOf(rule, level)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO observe.alert_history (rule_id, project_id, at, kind, level, value, threshold, grp) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
					rule.ID, rule.ProjectID, now, kind, level, v, threshold, g); err != nil {
					return err
				}
			}
			row := state
			if pending != nil {
				row = "pending"
				if sum.PendingSince == nil || pending.Before(*sum.PendingSince) {
					sum.PendingSince = pending
				}
			}
			var err error
			if row == "ok" {
				_, err = tx.Exec(ctx, `DELETE FROM observe.alert_groups WHERE rule_id = $1 AND grp = $2`, rule.ID, g)
			} else {
				_, err = tx.Exec(ctx, `INSERT INTO observe.alert_groups AS a (rule_id, grp, state, level, fired_level, last_value, last_fired_at, seen_at, pending_since)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $10) ON CONFLICT (rule_id, grp) DO UPDATE SET state = $3, level = $4, fired_level = $5, last_value = $6,
						last_fired_at = $7, seen_at = CASE WHEN $9 THEN $8 ELSE a.seen_at END, pending_since = $10`,
					rule.ID, g, row, level, firedLevel, v, fired, now, seen, pending)
			}
			if err != nil {
				return err
			}
			if event != "" {
				notes = append(notes, note{event, level, g, v})
			}
			switch {
			case state == "firing":
				sum.State = "firing"
			case state == "no_data" && sum.State == "ok":
				sum.State = "no_data"
			}
			if rank[level] > rank[sum.Level] {
				sum.Level = level
			}
			if rank[firedLevel] > rank[sum.FiredLevel] {
				sum.FiredLevel = firedLevel
			}
			if fired != nil && (sum.LastFiredAt == nil || fired.After(*sum.LastFiredAt)) {
				sum.LastFiredAt = fired
			}
		}
		_, v := worst(rule, all)
		_, err := tx.Exec(ctx, `UPDATE observe.alert_rules SET state = $2, last_value = $3, last_error = '', last_fired_at = $4, level = $5, fired_level = $6, groups_over = $7, pending_since = $8 WHERE id = $1`,
			rule.ID, sum.State, v, sum.LastFiredAt, sum.Level, sum.FiredLevel, over, sum.PendingSince)
		return err
	})
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, errRuleChanged) {
			m.deps.Log.Error("observe alert state", "rule", rule.ID, "err", err)
		}
		return
	}
	if over > 0 && rule.GroupsOver == 0 {
		m.deps.Log.Warn("observe alert has more groups than it evaluates", "rule", rule.ID, "groups", total, "max", maxAlertGroups)
	}
	for _, n := range notes {
		if err := m.notify(ctx, rule, n.event, n.level, n.group, n.v, now); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe alert notify", "rule", rule.ID, "err", err)
		}
	}
}

// transition is the rule's next state and level for value v (nil = no data) and the event to
// notify ("" = none). Firing and no data notify when they start and again after the cooldown while
// they last; rising from warning to critical notifies at once (alert.escalated, once per firing
// until the cooldown passes), falling back to warning does not; leaving firing or no data for ok
// resolves. Without data, noData decides: ok counts as not holding, alert enters no_data, keep
// stays in the current state (an error state becomes ok) without notifying.
//
// With ForMinutes a rule that is not firing first waits in state ok, pending since the condition
// started to hold (at either level); the first evaluation at which it does not hold ends the wait.
// Data that is missing under keep neither fires nor ends it.
func transition(rule AlertRule, v *float64, now time.Time) (state, level, event string, pending *time.Time) {
	again := rule.LastFiredAt == nil || now.Sub(*rule.LastFiredAt) >= time.Duration(rule.CooldownMinutes)*time.Minute
	if v != nil {
		level = levelOf(rule, *v)
	}
	switch {
	case v == nil && rule.NoData == "keep":
		if rule.State == "error" {
			return "ok", "", "", rule.PendingSince
		}
		return rule.State, rule.Level, "", rule.PendingSince
	case v == nil && rule.NoData == "alert":
		if rule.State != "no_data" || again {
			return "no_data", "", "alert.no_data", nil
		}
		return "no_data", "", "", nil
	case level != "":
		since := cmp.Or(rule.PendingSince, &now)
		switch {
		// Evaluations are a minute apart, give or take a tick.
		case rule.State != "firing" && rule.ForMinutes > 0 && now.Sub(*since) < time.Duration(rule.ForMinutes)*time.Minute-alertTick:
			if rule.State == "no_data" {
				event = "alert.resolved" // the data is back
			}
			return "ok", "", event, since
		case rule.State != "firing":
			return "firing", level, "alert.firing", nil
		case level == "critical" && rule.FiredLevel != "critical":
			return "firing", level, "alert.escalated", nil
		case again:
			return "firing", level, "alert.firing", nil
		}
		return "firing", level, "", nil
	case rule.State == "firing" || rule.State == "no_data":
		return "ok", "", "alert.resolved", nil
	}
	return "ok", "", "", nil
}

// historyKind names the transition from rule's state to state at level ("" = none to record).
func historyKind(rule AlertRule, state, level string) string {
	switch {
	case state == "firing" && rule.State != "firing":
		return "firing"
	case state == "firing" && rule.Level == "warning" && level == "critical":
		return "escalated"
	case state == "firing" && rule.Level == "critical" && level == "warning":
		return "deescalated"
	case state == "no_data" && rule.State != "no_data":
		return "no_data"
	case state == "ok" && (rule.State == "firing" || rule.State == "no_data"):
		return "resolved"
	}
	return ""
}

// AlertHistory is one state transition of a rule.
type AlertHistory struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`  // firing | escalated | deescalated | no_data | resolved
	Level     string    `json:"level"` // warning | critical, "" for no_data and resolved
	Value     *float64  `json:"value"`
	Threshold *float64  `json:"threshold"` // of the level
	Group     string    `json:"group"`     // groupBy rules: the group's value
}

// alertHistory pages a visible rule's transitions, newest first.
func (m *Module) alertHistory(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := &query{qs: r.URL.Query(), bad: map[string]string{}}
	limit, after, afterID := q.page()
	if err := q.err(); err != nil {
		return err
	}
	// The rule's own id (a uuid) from the visible rules: the history query then uses alert_history_rule_idx.
	var ruleID string
	err := m.db(ctx).QueryRow(ctx, `SELECT id::text FROM observe.alert_rules WHERE id::text = $1 AND project_id = ANY($2::uuid[])`,
		r.PathValue("id"), kernel.ProjectIDs(ctx)).Scan(&ruleID)
	if errors.Is(err, pgx.ErrNoRows) {
		return kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")
	}
	if err != nil {
		return fmt.Errorf("alert history rule: %w", err)
	}
	var a args
	cond := "rule_id = " + a.add(ruleID) + "::uuid"
	if after != nil { // lowercase uuid text sorts like the uuid, so the index order holds
		cond += " AND (at, id::text) < (" + a.add(*after) + ", " + a.add(afterID) + ")"
	}
	rows, _ := m.db(ctx).Query(ctx, `SELECT id::text, at, kind, level, value, threshold, grp FROM observe.alert_history WHERE `+cond+
		` ORDER BY at DESC, id DESC LIMIT `+a.add(limit+1), a...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AlertHistory])
	if err != nil {
		return fmt.Errorf("alert history: %w", err)
	}
	var next *string
	if len(list) > limit {
		list = list[:limit]
		next = cursor(list[limit-1].At, list[limit-1].ID)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"entries": list, "nextCursor": next})
	return nil
}

const (
	historyDays    = 90
	historyPerRule = 500
)

// pruneAlertHistory drops transitions older than historyDays and beyond the newest historyPerRule of each rule.
// ponytail: the per-rule cap scans the whole table, which these bounds keep small (rules x 500 rows).
func (m *Module) pruneAlertHistory(ctx context.Context, now time.Time) error {
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM observe.alert_history WHERE at < $1`, now.AddDate(0, 0, -historyDays)); err != nil {
		return fmt.Errorf("prune alert history: %w", err)
	}
	_, err := m.deps.Pool.Exec(ctx, `DELETE FROM observe.alert_history WHERE id IN (SELECT id FROM (
			SELECT id, row_number() OVER (PARTITION BY rule_id ORDER BY at DESC, id DESC) AS n FROM observe.alert_history) x WHERE n > $1)`, historyPerRule)
	if err != nil {
		return fmt.Errorf("prune alert history: %w", err)
	}
	return nil
}

// AlertPayload is the notification's structured Data (Generic webhook, Alphorn).
type AlertPayload struct {
	Event         string   `json:"event"` // alert.firing | alert.escalated | alert.no_data | alert.resolved | test
	Rule          string   `json:"rule"`
	RuleID        string   `json:"ruleId"`
	Org           string   `json:"org"`
	Project       string   `json:"project"`
	Signal        string   `json:"signal"`
	Metric        string   `json:"metric,omitempty"`
	Agg           string   `json:"agg"`
	Filters       string   `json:"filters"`
	Op            string   `json:"op"`
	Threshold     *float64 `json:"threshold"` // warning level
	Critical      *float64 `json:"critical"`
	Level         string   `json:"level,omitempty"` // firing and escalated: warning | critical
	Value         *float64 `json:"value"`
	WindowMinutes int      `json:"windowMinutes"`
	ForMinutes    int      `json:"forMinutes,omitempty"`
	At            string   `json:"at"`
	URL           string   `json:"url"` // the matching list in the dashboard; "" without PULSEWARD_BASE_URL
	GroupBy       string   `json:"groupBy,omitempty"`
	Group         *string  `json:"group,omitempty"` // groupBy rules: the group's value ("" = the attribute is missing)
}

// payload uses the slugs stored with the rule at its last save.
// ponytail: a renamed org or project keeps old slugs in links until the rule is saved again.
func (m *Module) payload(rule AlertRule, event, level, group string, v *float64, now time.Time) AlertPayload {
	org := rule.Org
	p := AlertPayload{Event: event, Rule: rule.Name, RuleID: rule.ID, Org: org, Project: rule.Project, Signal: rule.Signal, Metric: rule.Metric,
		Agg: rule.Agg, Filters: rule.Filters, Op: rule.Op, Threshold: rule.Threshold, Critical: rule.Critical, Level: level, Value: v,
		WindowMinutes: rule.WindowMinutes, ForMinutes: rule.ForMinutes, At: now.UTC().Format(time.RFC3339), GroupBy: rule.GroupBy}
	if rule.GroupBy != "" {
		p.Group = &group
	}
	if m.baseURL != "" {
		page := map[string]string{"logs": "logs", "spans": "traces", "metrics": "metrics"}[rule.Signal]
		qs, _ := url.ParseQuery(rule.Filters)
		switch { // the link narrows to the group (a missing attribute cannot be filtered)
		case rule.GroupBy == "" || group == "":
		case rule.GroupBy == "service.name":
			qs.Set("service", group)
		default:
			qs.Add("attr", rule.GroupBy+"="+group)
		}
		if rule.Signal == "metrics" {
			qs.Set("name", rule.Metric)
			qs.Set("agg", rule.Agg)
		}
		qs.Set("from", now.Add(-time.Duration(rule.WindowMinutes)*time.Minute*4).UTC().Format(time.RFC3339))
		qs.Set("to", now.UTC().Format(time.RFC3339))
		qs.Set("project", rule.Project)
		p.URL = m.baseURL + "/" + org + "/observe/" + page + "?" + qs.Encode()
	}
	return p
}

func fmtValue(v *float64) string {
	if v == nil {
		return "no data"
	}
	return strconv.FormatFloat(*v, 'g', 6, 64)
}

// conditionText is the rule's thresholds, e.g. "warning > 5, critical > 10".
func conditionText(rule AlertRule) string {
	var parts []string
	if rule.Threshold != nil {
		parts = append(parts, "warning "+rule.Op+" "+fmtValue(rule.Threshold))
	}
	if rule.Critical != nil {
		parts = append(parts, "critical "+rule.Op+" "+fmtValue(rule.Critical))
	}
	return strings.Join(parts, ", ")
}

// groupLabel names a group of a groupBy rule, e.g. "service.name=api".
func groupLabel(rule AlertRule, group string) string {
	if group == "" {
		return rule.GroupBy + " missing"
	}
	return rule.GroupBy + "=" + group
}

// notify sends event of rule to its notification channels; level is the level reached (firing,
// escalated), group the group of a groupBy rule.
func (m *Module) notify(ctx context.Context, rule AlertRule, event, level, group string, v *float64, now time.Time) error {
	p := m.payload(rule, event, level, group, v, now)
	what := rule.Signal + " " + rule.Agg
	if rule.Metric != "" {
		what = rule.Metric + " " + rule.Agg
	}
	sev, label, cond := kernel.SeverityWarning, "Warning", conditionText(rule)
	switch event {
	case "alert.firing", "alert.escalated":
		if level == "critical" {
			sev, label = kernel.SeverityCritical, "Critical"
		}
		if event == "alert.escalated" {
			label = "Escalated to critical"
		}
		cond = level + " " + rule.Op + " " + fmtValue(thresholdOf(rule, level))
	case "alert.resolved":
		sev, label = kernel.SeverityResolved, "Alert resolved"
	case "alert.no_data":
		label = "No data"
	case "test":
		sev, label = kernel.SeverityInfo, "Test alert"
	}
	fields := [][2]string{{"Value", fmtValue(v)}, {"Condition", cond}, {"Window", strconv.Itoa(rule.WindowMinutes) + " min"}, {"Project", rule.Project}}
	if rule.ForMinutes > 0 {
		fields = append(fields, [2]string{"For", strconv.Itoa(rule.ForMinutes) + " min"})
	}
	if level != "" {
		fields = append([][2]string{{"Level", level}}, fields...)
	}
	if rule.Filters != "" {
		fields = append(fields, [2]string{"Filters", rule.Filters})
	}
	title, dedup := label+": "+rule.Name, "observe.alert:"+rule.ID
	if rule.GroupBy != "" {
		gl := groupLabel(rule, group)
		fields = append([][2]string{{"Group", gl}}, fields...)
		title += " (" + gl + ")"
		dedup += ":" + group
		if len(dedup) > maxDedupKey { // core/notify cuts keys, so long values sharing a prefix would collide
			sum := sha256.Sum256([]byte(group))
			dedup = "observe.alert:" + rule.ID + ":" + hex.EncodeToString(sum[:])
		}
		what += " for " + gl
	}
	body := fmt.Sprintf("%s over %d min = %s (%s)", what, rule.WindowMinutes, fmtValue(v), cond)
	if event == "alert.no_data" {
		body = fmt.Sprintf("%s reported no data over the last %d min", what, rule.WindowMinutes)
	}
	var data map[string]any
	b, _ := json.Marshal(p)
	_ = json.Unmarshal(b, &data)
	return m.deps.Notify.Notify(ctx, kernel.Org{ID: rule.OrgID, Slug: rule.Org}, rule.Channels, kernel.Notification{
		Source:   "observe",
		Event:    event,
		Severity: sev,
		Title:    title,
		Body:     body,
		URL:      p.URL,
		Fields:   fields,
		Project:  &kernel.Project{ID: rule.ProjectID, OrgID: rule.OrgID, Slug: rule.Project},
		Data:     data,
		DedupKey: dedup,
	})
}
