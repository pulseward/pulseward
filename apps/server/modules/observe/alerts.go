package observe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/db"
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
// (logs: q, severity, service, traceId, attr, env; spans: service, status, minDuration, q
// (span name), attr, env; metrics: service, attr, env).

const (
	alertEvery   = time.Minute
	alertTick    = 15 * time.Second
	alertBatchSz = 50
	maxChannels  = 20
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
	State           string     `json:"state"` // ok | firing | no_data | error (the query failed: lastError)
	LastValue       *float64   `json:"lastValue"`
	LastError       string     `json:"lastError"`
	LastEvalAt      *time.Time `json:"lastEvalAt"`
	LastFiredAt     *time.Time `json:"lastFiredAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	Critical        *float64   `json:"critical"` // the critical level, beyond threshold in op's direction (null: warning only)
	Level           string     `json:"level"`    // firing: warning | critical, else ""
	FiredLevel      string     `json:"-"`        // the highest level notified since the rule started firing
}

const alertCols = `id::text, project_id::text, project_slug, org_slug, name, enabled, signal, filters, metric, agg, op, threshold, window_minutes, cooldown_minutes,
	no_data, channel_ids, org_id::text, state, last_value, last_error, last_eval_at, last_fired_at, created_at, updated_at, critical, level, fired_level`

// public is the rule as the API returns it.
func (r AlertRule) public() AlertRule {
	if r.Channels == nil {
		r.Channels = []string{}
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
	slugs := kernel.ProjectSlugs(ctx)
	out := make([]AlertRule, len(rules))
	for i, x := range rules {
		x.Project = slugs[x.ProjectID] // the current slug
		out[i] = x.public()
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": out})
	return nil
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
	if id != "" {
		if _, err := m.loadAlert(ctx, proj.ID, id); err != nil {
			return err
		}
	}
	in.Name, in.Filters, in.Metric = strings.TrimSpace(in.Name), strings.TrimPrefix(strings.TrimSpace(in.Filters), "?"), strings.TrimSpace(in.Metric)
	if in.CooldownMinutes == 0 {
		in.CooldownMinutes = 30
	}
	bad := map[string]string{}
	if in.Name == "" || len(in.Name) > 100 {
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
	if in.CooldownMinutes < 1 || in.CooldownMinutes > 10080 {
		bad["cooldownMinutes"] = "must be between 1 and 10080"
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
	rule := AlertRule{ProjectID: proj.ID, Signal: in.Signal, Filters: in.Filters, Metric: in.Metric, Agg: in.Agg, WindowMinutes: in.WindowMinutes}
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
	var rows pgx.Rows
	if id == "" {
		rows, _ = m.deps.Pool.Query(ctx, `INSERT INTO observe.alert_rules (project_id, name, enabled, signal, filters, metric, agg, op, threshold,
			window_minutes, cooldown_minutes, channel_ids, project_slug, org_slug, org_id, no_data, critical) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17) RETURNING `+alertCols,
			proj.ID, in.Name, in.Enabled, in.Signal, in.Filters, in.Metric, in.Agg, in.Op, in.Threshold, in.WindowMinutes, in.CooldownMinutes, in.Channels, proj.Slug, kernel.OrgFrom(ctx).Slug, proj.OrgID, in.NoData, in.Critical)
	} else {
		// A changed condition starts over (state ok, evaluated on the next tick).
		rows, _ = m.deps.Pool.Query(ctx, `UPDATE observe.alert_rules SET name = $3, enabled = $4, signal = $5, filters = $6, metric = $7, agg = $8,
			op = $9, threshold = $10, window_minutes = $11, cooldown_minutes = $12, channel_ids = $13, state = 'ok', last_error = '', last_eval_at = NULL,
			project_slug = $14, org_slug = $15, no_data = $16, critical = $17, level = '', fired_level = '', updated_at = now() WHERE project_id = $1 AND id::text = $2 RETURNING `+alertCols,
			proj.ID, id, in.Name, in.Enabled, in.Signal, in.Filters, in.Metric, in.Agg, in.Op, in.Threshold, in.WindowMinutes, in.CooldownMinutes, in.Channels,
			proj.Slug, kernel.OrgFrom(ctx).Slug, in.NoData, in.Critical)
	}
	saved, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[AlertRule])
	if err != nil {
		return fmt.Errorf("save alert: %w", err)
	}
	action, code := "observe.alert_rule.created", http.StatusCreated
	if id != "" {
		action, code = "observe.alert_rule.updated", http.StatusOK
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "alert_rule", TargetID: saved.ID,
		Meta: map[string]any{"name": saved.Name, "signal": saved.Signal, "op": saved.Op, "threshold": saved.Threshold, "critical": saved.Critical, "noData": saved.NoData, "channels": saved.Channels}})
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
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM observe.alert_rules WHERE id = $1`, rule.ID); err != nil {
		return fmt.Errorf("delete alert: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.alert_rule.deleted", OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "alert_rule",
		TargetID: rule.ID, Meta: map[string]any{"name": rule.Name}})
	w.WriteHeader(http.StatusNoContent)
	return nil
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
	v, err := m.evaluate(ctx, rule, now, false)
	if err != nil {
		var ae *kernel.APIError
		if !errors.As(err, &ae) {
			return err
		}
	}
	if err := m.notify(ctx, rule, "test", "", v, now); err != nil {
		return err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.alert_rule.tested", OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "alert_rule", TargetID: rule.ID})
	rule.LastValue = v
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rule": rule.public()})
	return nil
}

// evaluate computes the rule's value over [now-window, now). A count without matches is 0; an
// aggregation without data is nil. dryRun only validates (no database access for logs/spans).
func (m *Module) evaluate(ctx context.Context, rule AlertRule, now time.Time, dryRun bool) (*float64, error) {
	qs, _ := url.ParseQuery(rule.Filters)
	window := time.Duration(rule.WindowMinutes) * time.Minute
	q := &query{qs: qs, projects: []string{rule.ProjectID}, slugs: map[string]string{rule.ProjectID: rule.Project}, env: qs.Get("env"),
		from: now.Add(-window), to: now, step: window, bad: map[string]string{}}
	q.origin = q.from
	var a args
	var sql string
	switch rule.Signal {
	case "logs":
		sql = "SELECT count(*)::float8 FROM observe.logs t WHERE " + q.logFilter(&a)
	case "spans":
		cond := q.base(&a, "start_time")
		if s := qs.Get("service"); s != "" {
			cond += " AND t.service = " + a.add(s)
		}
		switch qs.Get("status") {
		case "":
		case "error":
			cond += " AND t.status_code = 2"
		case "ok":
			cond += " AND t.status_code <> 2"
		default:
			q.bad["status"] = "must be error or ok"
		}
		if s := qs.Get("minDuration"); s != "" {
			ms, err := parseMs(s)
			if err != nil {
				q.bad["minDuration"] = "must be a number of milliseconds"
			}
			cond += " AND t.duration_ns >= " + a.add(int64(ms*1e6))
		}
		if s := qs.Get("q"); s != "" {
			cond += " AND t.name ILIKE " + a.add(db.Contains(s))
		}
		cond += q.attrConds(&a, "t")
		expr := map[string]string{
			"count": "count(*)::float8", "errors": "(count(*) FILTER (WHERE t.status_code = 2))::float8",
			"error_rate": "(count(*) FILTER (WHERE t.status_code = 2))::float8 / NULLIF(count(*), 0)",
			"p95":        "percentile_cont(0.95) WITHIN GROUP (ORDER BY t.duration_ns) / 1e6",
		}[rule.Agg]
		sql = "SELECT " + expr + " FROM observe.spans t WHERE " + cond
	case "metrics":
		if dryRun {
			list, err := m.catalog(ctx, q.projects, q.slugs, rule.Metric)
			if err != nil || len(list) == 0 {
				return nil, err // a metric that has not arrived yet is allowed
			}
			if !slices.Contains(aggsFor(list[0]), rule.Agg) {
				return nil, kernel.Errorf(http.StatusUnprocessableEntity, "invalid", "Aggregation %s is not available for %s.", rule.Agg, rule.Metric)
			}
			return nil, nil
		}
		list, err := m.catalog(ctx, q.projects, q.slugs, rule.Metric)
		if err != nil || len(list) == 0 {
			return nil, err
		}
		s, err := m.metricSeries(ctx, q, list[0], rule.Agg, "", qs.Get("service"), qs["attr"])
		if err != nil || len(s.Series) == 0 || len(s.Series[0].Points) == 0 {
			return nil, err
		}
		return s.Series[0].Points[0].Value, nil
	}
	if err := q.err(); err != nil || dryRun {
		return nil, err
	}
	var v *float64
	if err := m.db(ctx).QueryRow(ctx, sql, a...).Scan(&v); err != nil {
		return nil, fmt.Errorf("evaluate alert: %w", err)
	}
	return v, nil
}

func parseMs(s string) (float64, error) {
	var ms float64
	_, err := fmt.Sscan(s, &ms)
	if err == nil && (ms < 0 || math.IsInf(ms, 0) || math.IsNaN(ms)) {
		err = errors.New("out of range")
	}
	return ms, err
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
// the same rule twice) and evaluates them one by one.
func (m *Module) evaluateDue(ctx context.Context, now time.Time) error {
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
			m.evaluateRule(ctx, rule, now)
		}
		if len(rules) < alertBatchSz || ctx.Err() != nil {
			return nil
		}
	}
}

func (m *Module) evaluateRule(ctx context.Context, rule AlertRule, now time.Time) {
	ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
	v, err := m.evaluate(ectx, rule, now, false)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.deps.Log.Warn("observe alert evaluation", "rule", rule.ID, "err", err)
			_, _ = m.deps.Pool.Exec(ctx, `UPDATE observe.alert_rules SET state = 'error', last_error = $2 WHERE id = $1`, rule.ID, clean(err.Error(), 300))
		}
		return
	}
	state, level, event := transition(rule, v, now)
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
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE observe.alert_rules SET state = $2, last_value = $3, last_error = '', last_fired_at = $4, level = $5, fired_level = $6 WHERE id = $1`,
			rule.ID, state, v, fired, level, firedLevel); err != nil {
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
		if ctx.Err() == nil {
			m.deps.Log.Error("observe alert state", "rule", rule.ID, "err", err)
		}
		return
	}
	if event != "" {
		if err := m.notify(ctx, rule, event, level, v, now); err != nil && ctx.Err() == nil {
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
func transition(rule AlertRule, v *float64, now time.Time) (state, level, event string) {
	again := rule.LastFiredAt == nil || now.Sub(*rule.LastFiredAt) >= time.Duration(rule.CooldownMinutes)*time.Minute
	if v != nil {
		level = levelOf(rule, *v)
	}
	switch {
	case v == nil && rule.NoData == "keep":
		if rule.State == "error" {
			return "ok", "", ""
		}
		return rule.State, rule.Level, ""
	case v == nil && rule.NoData == "alert":
		if rule.State != "no_data" || again {
			return "no_data", "", "alert.no_data"
		}
		return "no_data", "", ""
	case level != "":
		switch {
		case rule.State != "firing":
			return "firing", level, "alert.firing"
		case level == "critical" && rule.FiredLevel != "critical":
			return "firing", level, "alert.escalated"
		case again:
			return "firing", level, "alert.firing"
		}
		return "firing", level, ""
	case rule.State == "firing" || rule.State == "no_data":
		return "ok", "", "alert.resolved"
	}
	return "ok", "", ""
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
	rows, _ := m.db(ctx).Query(ctx, `SELECT id::text, at, kind, level, value, threshold FROM observe.alert_history WHERE `+cond+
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
	At            string   `json:"at"`
	URL           string   `json:"url"` // the matching list in the dashboard; "" without PULSEWARD_BASE_URL
}

// payload uses the slugs stored with the rule at its last save.
// ponytail: a renamed org or project keeps old slugs in links until the rule is saved again.
func (m *Module) payload(rule AlertRule, event, level string, v *float64, now time.Time) AlertPayload {
	org := rule.Org
	p := AlertPayload{Event: event, Rule: rule.Name, RuleID: rule.ID, Org: org, Project: rule.Project, Signal: rule.Signal, Metric: rule.Metric,
		Agg: rule.Agg, Filters: rule.Filters, Op: rule.Op, Threshold: rule.Threshold, Critical: rule.Critical, Level: level, Value: v,
		WindowMinutes: rule.WindowMinutes, At: now.UTC().Format(time.RFC3339)}
	if m.baseURL != "" {
		page := map[string]string{"logs": "logs", "spans": "traces", "metrics": "metrics"}[rule.Signal]
		qs, _ := url.ParseQuery(rule.Filters)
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

// notify sends event of rule to its notification channels; level is the level reached (firing, escalated).
func (m *Module) notify(ctx context.Context, rule AlertRule, event, level string, v *float64, now time.Time) error {
	p := m.payload(rule, event, level, v, now)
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
	if level != "" {
		fields = append([][2]string{{"Level", level}}, fields...)
	}
	if rule.Filters != "" {
		fields = append(fields, [2]string{"Filters", rule.Filters})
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
		Title:    label + ": " + rule.Name,
		Body:     body,
		URL:      p.URL,
		Fields:   fields,
		Project:  &kernel.Project{ID: rule.ProjectID, OrgID: rule.OrgID, Slug: rule.Project},
		Data:     data,
		DedupKey: "observe.alert:" + rule.ID,
	})
}
