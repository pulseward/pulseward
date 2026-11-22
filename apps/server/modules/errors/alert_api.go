package errors

import (
	"context"
	"crypto/rand"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// registerAlertAPI mounts the alert API under .../errors/alerts (types.ts mirrors it). Every route
// needs errors.settings.manage. Webhook URLs are write-only: responses carry each target's host.
//
//	GET    /alerts/rules             -> {rules: AlertRule[]}
//	POST   /alerts/rules  RuleInput  -> 201 {rule}               audit errors.alert_rule.created
//	PUT    /alerts/rules/{id}        -> {rule}                   audit errors.alert_rule.updated
//	DELETE /alerts/rules/{id}        -> 204                      audit errors.alert_rule.deleted
//	POST   /alerts/test {ruleId?, targets} -> {results: TestResult[]}  audit errors.alert_rule.tested
//	GET    /alerts/deliveries?rule=  -> {deliveries: AlertDelivery[]} (the 50 most recent)
//
// A target in RuleInput is {id?, type, url?}: a new target needs url; an existing one (id) keeps
// its stored URL unless url is set. ruleId lets a test use the stored URLs of a saved rule.
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "errors.settings.manage"
	r.Project("GET", "/alerts/rules", perm, m.listRules)
	r.Project("POST", "/alerts/rules", perm, m.saveRule)
	r.Project("PUT", "/alerts/rules/{id}", perm, m.saveRule)
	r.Project("DELETE", "/alerts/rules/{id}", perm, m.deleteRule)
	r.Project("POST", "/alerts/test", perm, m.testTargets)
	r.Project("GET", "/alerts/deliveries", perm, m.listDeliveries)
}

type alertFrequency struct {
	Count   int `json:"count"`
	Minutes int `json:"minutes"`
}

type alertTriggers struct {
	NewIssue   bool            `json:"newIssue"`
	Regression bool            `json:"regression"`
	Frequency  *alertFrequency `json:"frequency"` // null = off; "more than count events in minutes"
}

type alertFilters struct {
	Environment string `json:"environment"` // "" = any
	MinLevel    string `json:"minLevel"`    // "" = any
}

type targetInput struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

type ruleInput struct {
	Name            string        `json:"name"`
	Enabled         bool          `json:"enabled"`
	Triggers        alertTriggers `json:"triggers"`
	Filters         alertFilters  `json:"filters"`
	CooldownMinutes int           `json:"cooldownMinutes"` // 0 = default (30)
	Targets         []targetInput `json:"targets"`
}

type targetJSON struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Host string `json:"host"`
}

type ruleJSON struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Enabled         bool          `json:"enabled"`
	Triggers        alertTriggers `json:"triggers"`
	Filters         alertFilters  `json:"filters"`
	CooldownMinutes int           `json:"cooldownMinutes"`
	Targets         []targetJSON  `json:"targets"`
	CreatedAt       time.Time     `json:"createdAt"`
	UpdatedAt       time.Time     `json:"updatedAt"`
}

func (r *alertRule) json() ruleJSON {
	out := ruleJSON{ID: r.ID, Name: r.Name, Enabled: r.Enabled, CooldownMinutes: r.CooldownMinutes,
		Triggers: alertTriggers{NewIssue: r.OnNew, Regression: r.OnRegression},
		Filters:  alertFilters{Environment: r.Environment, MinLevel: r.MinLevel},
		Targets:  make([]targetJSON, len(r.Targets)), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if r.FreqCount != nil {
		out.Triggers.Frequency = &alertFrequency{Count: *r.FreqCount, Minutes: *r.FreqMinutes}
	}
	for i, t := range r.Targets {
		out.Targets[i] = targetJSON{ID: t.ID, Type: t.Type, Host: t.Host}
	}
	return out
}

const (
	maxTargets  = 5
	defCooldown = 30
)

var (
	errRuleNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")
	errNoKey        = kernel.Errorf(http.StatusServiceUnavailable, "no_secret_key", "Set PULSEWARD_SECRET_KEY to store webhook URLs.")
)

func newTargetID() string { return strings.ToLower(rand.Text()[:12]) }

// resolveTargets validates in against the rule's existing targets and seals new URLs.
func (m *Module) resolveTargets(in []targetInput, existing []alertTarget, bad map[string]string) ([]alertTarget, error) {
	if len(in) == 0 {
		bad["targets"] = "add at least one webhook"
	} else if len(in) > maxTargets {
		bad["targets"] = fmt.Sprintf("at most %d webhooks", maxTargets)
	}
	out := make([]alertTarget, 0, len(in))
	for i, t := range in {
		f := "targets." + strconv.Itoa(i) + "."
		if !slices.Contains(targetTypes, t.Type) {
			bad[f+"type"] = "must be slack, discord, teams, googlechat or generic"
		}
		var cur *alertTarget
		if t.ID != "" {
			if j := slices.IndexFunc(existing, func(x alertTarget) bool { return x.ID == t.ID }); j >= 0 {
				cur = &existing[j]
			} else {
				bad[f+"id"] = "is not a webhook of this rule"
				continue
			}
		}
		u := strings.TrimSpace(t.URL)
		switch {
		case u == "" && cur == nil:
			bad[f+"url"] = "is required"
		case u == "":
			out = append(out, alertTarget{ID: cur.ID, Type: t.Type, Host: cur.Host, URL: cur.URL})
		case len(u) > 2048:
			bad[f+"url"] = "is too long"
		default:
			if err := safehttp.CheckURL(u); err != nil {
				bad[f+"url"] = err.Error()
				continue
			}
			sealed, err := m.alerts.seal(u)
			if err != nil {
				return nil, errNoKey
			}
			pu, _ := url.Parse(u)
			id := newTargetID()
			if cur != nil {
				id = cur.ID
			}
			out = append(out, alertTarget{ID: id, Type: t.Type, Host: pu.Hostname(), URL: sealed})
		}
	}
	return out, nil
}

// loadRule returns the current project's rule {id}, or errRuleNotFound.
func (m *Module) loadRule(ctx context.Context, id string) (alertRule, error) {
	if !uuidExactRe.MatchString(id) {
		return alertRule{}, errRuleNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE project_id = $1 AND id = $2`,
		kernel.ProjectFrom(ctx).ID, id)
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if stderrors.Is(err, pgx.ErrNoRows) {
		return alertRule{}, errRuleNotFound
	}
	if err != nil {
		return alertRule{}, fmt.Errorf("load rule: %w", err)
	}
	return r, nil
}

func (m *Module) listRules(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+ruleCols+` FROM errors.alert_rules WHERE project_id = $1 ORDER BY name, id`,
		kernel.ProjectFrom(r.Context()).ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}
	out := make([]ruleJSON, len(rules))
	for i := range rules {
		out[i] = rules[i].json()
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": out})
	return nil
}

// saveRule creates a rule (POST) or replaces rule {id} (PUT).
func (m *Module) saveRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	var cur alertRule
	if id := r.PathValue("id"); id != "" {
		var err error
		if cur, err = m.loadRule(ctx, id); err != nil {
			return err
		}
	}
	var in ruleInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		bad["name"] = "is required"
	} else if utf8.RuneCountInString(in.Name) > 100 {
		bad["name"] = "must be at most 100 characters"
	}
	tr := in.Triggers
	if !tr.NewIssue && !tr.Regression && tr.Frequency == nil {
		bad["triggers"] = "choose at least one trigger"
	}
	var fc, fm *int
	if f := tr.Frequency; f != nil {
		if f.Count < 1 || f.Count > 10000 {
			bad["triggers.frequency.count"] = "must be between 1 and 10000"
		}
		if f.Minutes < 1 || f.Minutes > 1440 {
			bad["triggers.frequency.minutes"] = "must be between 1 and 1440"
		}
		fc, fm = &f.Count, &f.Minutes
	}
	in.Filters.Environment = strings.TrimSpace(in.Filters.Environment)
	if len(in.Filters.Environment) > 100 {
		bad["filters.environment"] = "must be at most 100 characters"
	}
	if l := in.Filters.MinLevel; l != "" && !slices.Contains(levels, l) {
		bad["filters.minLevel"] = "must be fatal, error, warning, info or debug"
	}
	if in.CooldownMinutes == 0 {
		in.CooldownMinutes = defCooldown
	}
	if in.CooldownMinutes < 1 || in.CooldownMinutes > 1440 {
		bad["cooldownMinutes"] = "must be between 1 and 1440"
	}
	targets, err := m.resolveTargets(in.Targets, cur.Targets, bad)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}

	var rows pgx.Rows
	args := []any{p.ID, in.Name, in.Enabled, tr.NewIssue, tr.Regression, fc, fm, in.Filters.Environment, in.Filters.MinLevel,
		in.CooldownMinutes, targets}
	action, status := "errors.alert_rule.created", http.StatusCreated
	if cur.ID == "" {
		rows, _ = m.deps.Pool.Query(ctx, `INSERT INTO errors.alert_rules (project_id, name, enabled, on_new, on_regression, freq_count,
			freq_minutes, environment, min_level, cooldown_minutes, targets) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			RETURNING `+ruleCols, args...)
	} else {
		action, status = "errors.alert_rule.updated", http.StatusOK
		rows, _ = m.deps.Pool.Query(ctx, `UPDATE errors.alert_rules SET name = $2, enabled = $3, on_new = $4, on_regression = $5,
			freq_count = $6, freq_minutes = $7, environment = $8, min_level = $9, cooldown_minutes = $10, targets = $11, updated_at = now()
			WHERE project_id = $1 AND id = $12 RETURNING `+ruleCols, append(args, cur.ID)...)
	}
	rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errRuleNotFound // deleted meanwhile
	}
	if err != nil {
		return fmt.Errorf("save rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: p.OrgID, ProjectID: p.ID, TargetType: "alert_rule",
		TargetID: rule.ID, Meta: ruleMeta(&rule)})
	kernel.WriteJSON(w, status, map[string]any{"rule": rule.json()})
	return nil
}

// ruleMeta is the audit meta of a rule: never URLs, only target types and hosts.
func ruleMeta(r *alertRule) map[string]any {
	targets := make([]string, len(r.Targets))
	for i, t := range r.Targets {
		targets[i] = t.Type + " " + t.Host
	}
	return map[string]any{"name": r.Name, "enabled": r.Enabled, "targets": targets}
}

func (m *Module) deleteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rule, err := m.loadRule(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	p := kernel.ProjectFrom(ctx)
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM errors.alert_rules WHERE project_id = $1 AND id = $2`, p.ID, rule.ID)
	if err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRuleNotFound
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.alert_rule.deleted", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "alert_rule", TargetID: rule.ID, Meta: ruleMeta(&rule)})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type testResult struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	Host     string `json:"host"`
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
}

// testTargets sends a sample alert to each target right away and records the deliveries.
func (m *Module) testTargets(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		RuleID  string        `json:"ruleId"`
		Name    string        `json:"name"`
		Targets []targetInput `json:"targets"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var cur alertRule
	if in.RuleID != "" {
		var err error
		if cur, err = m.loadRule(ctx, in.RuleID); err != nil {
			return err
		}
	}
	bad := map[string]string{}
	targets, err := m.resolveTargets(in.Targets, cur.Targets, bad)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	org, p := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	now := time.Now().UTC()
	payload := alertPayload{Event: "test", Rule: cut(strings.TrimSpace(in.Name), 100), Project: p.Slug, Org: org.Slug, Environment: "production",
		Issue: alertIssue{ShortID: strings.ToUpper(p.Slug) + "-0", Title: "Test alert from Pulseward", Culprit: "This is what an alert looks like.",
			Level: "error", Status: "unresolved", FirstSeen: now, LastSeen: now, EventCount: 1}}
	if m.alerts.baseURL != "" {
		payload.Issue.URL = m.alerts.baseURL + "/" + org.Slug + "/errors/issues?project=" + p.Slug
	}
	var ruleID *string
	if cur.ID != "" {
		ruleID = &cur.ID
	}
	results := make([]testResult, len(targets))
	// ponytail: sequential, at most 5 targets x the client timeout; parallelize if that wait hurts.
	for i, t := range targets {
		err := m.send(ctx, t, payload)
		res := testResult{TargetID: t.ID, Type: t.Type, Host: t.Host, OK: err == nil}
		status, lastErr := "sent", ""
		if err != nil {
			status, lastErr = "failed", errText(err)
			res.Error = lastErr
		}
		results[i] = res
		if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO errors.alert_deliveries (project_id, rule_id, target_id, target_type, target_host,
			trigger, payload, status, attempts, last_error, sent_at) VALUES ($1, $2, $3, $4, $5, 'test', $6, $7, 1, $8,
			CASE WHEN $7 = 'sent' THEN now() END)`, p.ID, ruleID, t.ID, t.Type, t.Host, payload, status, lastErr); err != nil {
			return fmt.Errorf("record test delivery: %w", err)
		}
	}
	meta := ruleMeta(&alertRule{Name: payload.Rule, Targets: targets})
	delete(meta, "enabled")
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "errors.alert_rule.tested", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "alert_rule", TargetID: cur.ID, Meta: meta})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
	return nil
}

type deliveryJSON struct {
	ID            string     `json:"id"`
	RuleID        *string    `json:"ruleId"`
	RuleName      *string    `json:"ruleName"`
	IssueNumber   *int64     `json:"issueNumber"`
	IssueTitle    *string    `json:"issueTitle"`
	Trigger       string     `json:"trigger"`
	TargetType    string     `json:"targetType"`
	TargetHost    string     `json:"targetHost"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	LastError     string     `json:"lastError"`
	CreatedAt     time.Time  `json:"createdAt"`
	SentAt        *time.Time `json:"sentAt"`
	NextAttemptAt time.Time  `json:"nextAttemptAt"`
}

func (m *Module) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var a args
	sql := `SELECT d.id::text, d.rule_id::text, r.name, i.number, i.title, d.trigger, d.target_type, d.target_host, d.status,
		d.attempts, d.last_error, d.created_at, d.sent_at, d.next_attempt_at
		FROM errors.alert_deliveries d LEFT JOIN errors.alert_rules r ON r.id = d.rule_id LEFT JOIN errors.issues i ON i.id = d.issue_id
		WHERE d.project_id = ` + a.add(kernel.ProjectFrom(ctx).ID)
	if id := r.URL.Query().Get("rule"); id != "" {
		if !uuidExactRe.MatchString(id) {
			return kernel.Invalid(map[string]string{"rule": "is invalid"})
		}
		sql += " AND d.rule_id = " + a.add(id)
	}
	rows, _ := m.deps.Pool.Query(ctx, sql+" ORDER BY d.created_at DESC, d.id DESC LIMIT 50", a...)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[deliveryJSON])
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": list})
	return nil
}
