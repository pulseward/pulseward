package observe

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Alerts on queries: a rule counts or aggregates the logs, spans or metric points of one project
// that match a list page's filters over the last window_minutes, every minute, and compares the
// value with a threshold. When the condition starts to hold it fires (webhooks), again at most
// once per cooldown while it holds, and sends "resolved" when it stops. Deliveries go through an
// outbox (alert_deliver.go). Webhook URLs are sealed like Errors' (PULSEWARD_SECRET_KEY) and
// write-only.
//
//	GET    /alerts (org-wide, observe.overview.view)              -> {rules: AlertRule[]}
//	GET    /alerts/{id}/deliveries (org-wide)                      -> {deliveries: AlertDelivery[]} (50 newest)
//	POST   /projects/{project}/observe/alerts RuleInput            -> 201 {rule}  audit observe.alert_rule.created
//	PUT    /projects/{project}/observe/alerts/{id} RuleInput        -> {rule}      audit observe.alert_rule.updated
//	DELETE /projects/{project}/observe/alerts/{id}                  -> 204         audit observe.alert_rule.deleted
//	POST   /projects/{project}/observe/alerts/{id}/test             -> {rule} (evaluates now, queues a test delivery per target)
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
	maxTargets   = 10
)

var (
	spanAggs    = []string{"count", "errors", "error_rate", "p95"}
	alertOps    = []string{">", ">=", "<", "<="}
	targetTypes = []string{"generic", "slack", "discord", "teams", "googlechat"}
)

type alertTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Host string `json:"host"`
	URL  string `json:"url,omitempty"` // sealed; never leaves the server
}

type AlertRule struct {
	ID              string        `json:"id"`
	ProjectID       string        `json:"-"`
	Project         string        `json:"project"`
	Org             string        `json:"-"`
	Name            string        `json:"name"`
	Enabled         bool          `json:"enabled"`
	Signal          string        `json:"signal"`
	Filters         string        `json:"filters"`
	Metric          string        `json:"metric"`
	Agg             string        `json:"agg"`
	Op              string        `json:"op"`
	Threshold       float64       `json:"threshold"`
	WindowMinutes   int           `json:"windowMinutes"`
	CooldownMinutes int           `json:"cooldownMinutes"`
	Targets         []alertTarget `json:"targets"`
	State           string        `json:"state"` // ok | firing | error (the query failed: lastError)
	LastValue       *float64      `json:"lastValue"`
	LastError       string        `json:"lastError"`
	LastEvalAt      *time.Time    `json:"lastEvalAt"`
	LastFiredAt     *time.Time    `json:"lastFiredAt"`
	CreatedAt       time.Time     `json:"createdAt"`
	UpdatedAt       time.Time     `json:"updatedAt"`
}

const alertCols = `id::text, project_id::text, project_slug, org_slug, name, enabled, signal, filters, metric, agg, op, threshold, window_minutes, cooldown_minutes,
	targets, state, last_value, last_error, last_eval_at, last_fired_at, created_at, updated_at`

// public strips the sealed URLs.
func (r AlertRule) public() AlertRule {
	r.Targets = slices.Clone(r.Targets)
	for i := range r.Targets {
		r.Targets[i].URL = ""
	}
	if r.Targets == nil {
		r.Targets = []alertTarget{}
	}
	return r
}

func (m *Module) registerAlerts(r *kernel.Router) {
	const view, manage = "observe.overview.view", "observe.alerts.manage"
	r.OrgWide("GET", "/alerts", view, m.listAlerts)
	r.OrgWide("GET", "/alerts/{id}/deliveries", view, m.listDeliveries)
	r.Project("POST", "/alerts", manage, m.saveAlert)
	r.Project("PUT", "/alerts/{id}", manage, m.saveAlert)
	r.Project("DELETE", "/alerts/{id}", manage, m.deleteAlert)
	r.Project("POST", "/alerts/{id}/test", manage, m.testAlert)
}

func (m *Module) listAlerts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+alertCols+` FROM observe.alert_rules WHERE project_id = ANY($1::uuid[]) ORDER BY lower(name), id LIMIT 1000`,
		kernel.ProjectIDs(ctx))
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AlertRule])
	if err != nil {
		return fmt.Errorf("list alerts: %w", err)
	}
	slugs := projectSlugs(ctx)
	out := make([]AlertRule, len(rules))
	for i, x := range rules {
		x.Project = slugs[x.ProjectID] // the current slug
		out[i] = x.public()
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": out})
	return nil
}

type AlertDelivery struct {
	ID         string     `json:"id"`
	Event      string     `json:"event"`
	TargetType string     `json:"targetType"`
	TargetHost string     `json:"targetHost"`
	Status     string     `json:"status"`
	Attempts   int        `json:"attempts"`
	LastError  string     `json:"lastError"`
	CreatedAt  time.Time  `json:"createdAt"`
	SentAt     *time.Time `json:"sentAt"`
}

func (m *Module) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, event, target_type, target_host, status, attempts, last_error, created_at, sent_at
		FROM observe.alert_deliveries WHERE project_id = ANY($1::uuid[]) AND rule_id::text = $2 ORDER BY created_at DESC LIMIT 50`,
		kernel.ProjectIDs(ctx), r.PathValue("id"))
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AlertDelivery])
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	if list == nil {
		list = []AlertDelivery{}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": list})
	return nil
}

type alertInput struct {
	Name            string  `json:"name"`
	Enabled         bool    `json:"enabled"`
	Signal          string  `json:"signal"`
	Filters         string  `json:"filters"`
	Metric          string  `json:"metric"`
	Agg             string  `json:"agg"`
	Op              string  `json:"op"`
	Threshold       float64 `json:"threshold"`
	WindowMinutes   int     `json:"windowMinutes"`
	CooldownMinutes int     `json:"cooldownMinutes"`
	Targets         []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"targets"`
}

func (m *Module) getAlert(ctx context.Context, projectID, id string) (AlertRule, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+alertCols+` FROM observe.alert_rules WHERE project_id = $1 AND id::text = $2`, projectID, id)
	rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[AlertRule])
	if errors.Is(err, pgx.ErrNoRows) {
		return rule, kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")
	}
	return rule, err
}

func newTargetID() string { return strings.ToLower(rand.Text()[:12]) }

func (m *Module) saveAlert(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	var in alertInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var cur AlertRule
	id := r.PathValue("id")
	if id != "" {
		var err error
		if cur, err = m.getAlert(ctx, proj.ID, id); err != nil {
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
	if !slices.Contains(alertOps, in.Op) {
		bad["op"] = "must be >, >=, < or <="
	}
	if math.IsNaN(in.Threshold) || math.IsInf(in.Threshold, 0) {
		bad["threshold"] = "must be a number"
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
	if len(in.Targets) == 0 || len(in.Targets) > maxTargets {
		bad["targets"] = fmt.Sprintf("needs 1 to %d webhooks", maxTargets)
	}
	var targets []alertTarget
	for i, t := range in.Targets {
		field := fmt.Sprintf("targets.%d", i)
		if !slices.Contains(targetTypes, t.Type) {
			bad[field] = "has an unknown type"
			continue
		}
		if t.URL == "" {
			j := slices.IndexFunc(cur.Targets, func(x alertTarget) bool { return x.ID == t.ID })
			if t.ID == "" || j < 0 {
				bad[field] = "needs a URL"
				continue
			}
			keep := cur.Targets[j]
			keep.Type = t.Type
			targets = append(targets, keep)
			continue
		}
		if err := checkWebhook(t.URL); err != nil {
			bad[field] = "URL " + err.Error()
			continue
		}
		sealed, err := m.alerts.seal(t.URL)
		if errors.Is(err, errNoSecretKey) {
			return kernel.Errorf(http.StatusConflict, "no_secret_key", "Alerts need PULSEWARD_SECRET_KEY to store webhook URLs.")
		}
		if err != nil {
			return fmt.Errorf("seal webhook: %w", err)
		}
		u, _ := url.Parse(t.URL)
		targets = append(targets, alertTarget{ID: newTargetID(), Type: t.Type, Host: u.Hostname(), URL: sealed})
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
	tj, _ := json.Marshal(targets)
	var rows pgx.Rows
	if id == "" {
		rows, _ = m.deps.Pool.Query(ctx, `INSERT INTO observe.alert_rules (project_id, name, enabled, signal, filters, metric, agg, op, threshold,
			window_minutes, cooldown_minutes, targets, project_slug, org_slug) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14) RETURNING `+alertCols,
			proj.ID, in.Name, in.Enabled, in.Signal, in.Filters, in.Metric, in.Agg, in.Op, in.Threshold, in.WindowMinutes, in.CooldownMinutes, tj, proj.Slug, kernel.OrgFrom(ctx).Slug)
	} else {
		// A changed condition starts over (state ok, evaluated on the next tick).
		rows, _ = m.deps.Pool.Query(ctx, `UPDATE observe.alert_rules SET name = $3, enabled = $4, signal = $5, filters = $6, metric = $7, agg = $8,
			op = $9, threshold = $10, window_minutes = $11, cooldown_minutes = $12, targets = $13, state = 'ok', last_error = '', last_eval_at = NULL,
			project_slug = $14, org_slug = $15, updated_at = now() WHERE project_id = $1 AND id::text = $2 RETURNING `+alertCols,
			proj.ID, id, in.Name, in.Enabled, in.Signal, in.Filters, in.Metric, in.Agg, in.Op, in.Threshold, in.WindowMinutes, in.CooldownMinutes, tj,
			proj.Slug, kernel.OrgFrom(ctx).Slug)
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
		Meta: map[string]any{"name": saved.Name, "signal": saved.Signal, "op": saved.Op, "threshold": saved.Threshold, "targets": len(saved.Targets)}})
	kernel.WriteJSON(w, code, map[string]any{"rule": saved.public()})
	return nil
}

func (m *Module) deleteAlert(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	rule, err := m.getAlert(ctx, proj.ID, r.PathValue("id"))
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

// testAlert evaluates the rule now (without changing its state) and queues a test delivery to each target.
func (m *Module) testAlert(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	rule, err := m.getAlert(ctx, proj.ID, r.PathValue("id"))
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
	p := m.payload(rule, "test", v, now)
	if err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error { return enqueueDeliveries(ctx, tx, rule, p) }); err != nil {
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
			cond += " AND t.name ILIKE " + a.add(like(s))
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
	if err := m.deps.Pool.QueryRow(ctx, sql, a...).Scan(&v); err != nil {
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
	for {
		if err := m.evaluateDue(ctx, time.Now()); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe alerts", "err", err)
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
	firing := v != nil && holds(rule.Op, *v, rule.Threshold)
	event := ""
	switch {
	case firing && (rule.State != "firing" || rule.LastFiredAt == nil || now.Sub(*rule.LastFiredAt) >= time.Duration(rule.CooldownMinutes)*time.Minute):
		event = "observe.alert.firing"
	case !firing && rule.State == "firing":
		event = "observe.alert.resolved"
	}
	state := "ok"
	if firing {
		state = "firing"
	}
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		fired := rule.LastFiredAt
		if event == "observe.alert.firing" {
			fired = &now
		}
		if _, err := tx.Exec(ctx, `UPDATE observe.alert_rules SET state = $2, last_value = $3, last_error = '', last_fired_at = $4 WHERE id = $1`,
			rule.ID, state, v, fired); err != nil {
			return err
		}
		if event == "" {
			return nil
		}
		return enqueueDeliveries(ctx, tx, rule, m.payload(rule, event, v, now))
	})
	if err != nil && ctx.Err() == nil {
		m.deps.Log.Error("observe alert state", "rule", rule.ID, "err", err)
	}
}

// AlertPayload is the generic webhook body; the chat formats are rendered from it.
type AlertPayload struct {
	Event         string   `json:"event"` // observe.alert.firing | observe.alert.resolved | test
	Rule          string   `json:"rule"`
	RuleID        string   `json:"ruleId"`
	Org           string   `json:"org"`
	Project       string   `json:"project"`
	Signal        string   `json:"signal"`
	Metric        string   `json:"metric,omitempty"`
	Agg           string   `json:"agg"`
	Filters       string   `json:"filters"`
	Op            string   `json:"op"`
	Threshold     float64  `json:"threshold"`
	Value         *float64 `json:"value"`
	WindowMinutes int      `json:"windowMinutes"`
	At            string   `json:"at"`
	URL           string   `json:"url"` // the matching list in the dashboard; "" without PULSEWARD_BASE_URL
}

// payload uses the slugs stored with the rule at its last save.
// ponytail: a renamed org or project keeps old slugs in links until the rule is saved again.
func (m *Module) payload(rule AlertRule, event string, v *float64, now time.Time) AlertPayload {
	org := rule.Org
	p := AlertPayload{Event: event, Rule: rule.Name, RuleID: rule.ID, Org: org, Project: rule.Project, Signal: rule.Signal, Metric: rule.Metric,
		Agg: rule.Agg, Filters: rule.Filters, Op: rule.Op, Threshold: rule.Threshold, Value: v, WindowMinutes: rule.WindowMinutes, At: now.UTC().Format(time.RFC3339)}
	if m.alerts.baseURL != "" {
		page := map[string]string{"logs": "logs", "spans": "traces", "metrics": "metrics"}[rule.Signal]
		qs, _ := url.ParseQuery(rule.Filters)
		if rule.Signal == "metrics" {
			qs.Set("name", rule.Metric)
			qs.Set("agg", rule.Agg)
		}
		qs.Set("from", now.Add(-time.Duration(rule.WindowMinutes)*time.Minute*4).UTC().Format(time.RFC3339))
		qs.Set("to", now.UTC().Format(time.RFC3339))
		p.URL = m.alerts.baseURL + "/" + org + "/" + rule.Project + "/observe/" + page + "?" + qs.Encode()
	}
	return p
}

func enqueueDeliveries(ctx context.Context, tx pgx.Tx, rule AlertRule, p AlertPayload) error {
	body, _ := json.Marshal(p)
	for _, t := range rule.Targets {
		if _, err := tx.Exec(ctx, `INSERT INTO observe.alert_deliveries (project_id, rule_id, target_id, target_type, target_host, event, payload)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, rule.ProjectID, rule.ID, t.ID, t.Type, t.Host, p.Event, body); err != nil {
			return fmt.Errorf("queue delivery: %w", err)
		}
	}
	return nil
}
