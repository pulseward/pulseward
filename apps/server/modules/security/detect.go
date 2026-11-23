package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Platform detection: after a batch is stored, every rule a new event matches is evaluated for the
// event's subject (IP or account) over the rule's window, across all projects (apps) of the
// organization. A rule over its limit raises a finding, or updates the open one for the same
// rule and subject (dedup). A subject whose finding was marked a false positive in the last 24
// hours, or resolved in the last 30 minutes, raises nothing (suppression, cooldown).
//
// The SDK runs its own rules in the app and blocks there in real time (model.go sdkRules); its
// detections arrive as detection.* events and become findings through sdk_detection.

type platformRule struct {
	Name, Title, Description string
	Severity                 string // "" = the event's severity (sdk_detection)
	Subject                  string // ip | account
	Unit                     string // what Measure counts, for the evidence summary
	Match                    func(*event) bool
	Where                    string // SQL predicate on security.events
	// Measure is the SQL aggregate compared with the limit. It may use $4 (the event's country)
	// and $5 (the event's id).
	Measure string
	Default ruleConfig
}

var platformRules = []*platformRule{
	{
		Name: "brute_force_ip", Title: "Brute force from an IP", Severity: "high", Subject: "ip", Unit: "failed sign-ins",
		Description: "Failed sign-ins and code checks from one IP across all apps.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL, Measure: "count(*)",
		Default: ruleConfig{true, 20, 600, 3600}, // shared with the SDK: same defaults

	},
	{
		Name: "brute_force_account", Title: "Brute force on an account", Severity: "high", Subject: "account", Unit: "failed sign-ins",
		Description: "Failed sign-ins for one account across all apps.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL, Measure: "count(*)",
		Default: ruleConfig{true, 10, 600, 900}, // shared with the SDK: same defaults

	},
	{
		Name: "credential_stuffing", Title: "Credential stuffing", Severity: "critical", Subject: "ip", Unit: "accounts",
		Description: "Failed sign-ins for many different accounts from one IP.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL,
		Measure: "count(DISTINCT NULLIF(COALESCE(NULLIF(email_hash, ''), actor_id), ''))",
		Default: ruleConfig{true, 5, 600, 0},
	},
	{
		Name: "distributed_attack", Title: "Distributed attack on an account", Severity: "high", Subject: "account", Unit: "IPs",
		Description: "Failed sign-ins for one account from many different IPs.",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL, Measure: "count(DISTINCT NULLIF(ip_hash, ''))",
		Default: ruleConfig{true, 5, 1800, 0},
	},
	{
		Name: "multi_app", Title: "Attack across several apps", Severity: "high", Subject: "ip", Unit: "apps",
		Description: "Failed sign-ins from one IP in several projects (at least 5 failures).",
		Match:       func(e *event) bool { return e.failedAuth() }, Where: failedAuthSQL,
		Measure: "CASE WHEN count(*) >= 5 THEN count(DISTINCT project_id) ELSE 0 END",
		Default: ruleConfig{true, 2, 1800, 0},
	},
	{
		Name: "impossible_travel", Title: "Impossible travel", Severity: "medium", Subject: "account", Unit: "countries",
		Description: "Successful sign-ins of one account from different countries within the window (needs PULSEWARD_GEOIP_DB).",
		Match:       func(e *event) bool { return e.Type == "auth.login.succeeded" && e.Country != "" },
		Where:       "type = 'auth.login.succeeded' AND country <> ''", Measure: "count(DISTINCT country)",
		Default: ruleConfig{true, 2, 7200, 0},
	},
	{
		Name: "new_country", Title: "Sign-in from a new country", Severity: "low", Subject: "account", Unit: "new country",
		Description: "A successful sign-in from a country the account has not signed in from within the window (needs PULSEWARD_GEOIP_DB).",
		Match:       func(e *event) bool { return e.Type == "auth.login.succeeded" && e.Country != "" },
		Where:       "type = 'auth.login.succeeded' AND country <> ''",
		Measure:     "(count(*) FILTER (WHERE country <> $4::text) > 0 AND count(*) FILTER (WHERE country = $4::text AND id <> $5::uuid) = 0)::int",
		Default:     ruleConfig{true, 1, 30 * 86400, 0},
	},
	{
		Name: "api_hammering", Title: "API hammering", Severity: "medium", Subject: "ip", Unit: "rate limited requests",
		Description: "Rate limited or abusive API requests from one IP.",
		Match:       func(e *event) bool { return e.Type == "rate.limited" || e.Type == "api.abuse" },
		Where:       "type IN ('rate.limited', 'api.abuse')", Measure: "count(*)",
		Default: ruleConfig{true, 20, 300, 0},
	},
	{
		Name: "probing", Title: "Unusual denials (probing)", Severity: "medium", Subject: "ip", Unit: "denied requests",
		Description: "Access denials, unauthenticated calls and rejected input from one IP: endpoint enumeration or permission probing.",
		Match: func(e *event) bool {
			return e.Outcome == "denied" || e.Type == "access.unauthenticated" || e.Type == "input.rejected"
		},
		Where:   "(outcome = 'denied' OR type IN ('access.unauthenticated', 'input.rejected'))",
		Measure: "count(*)", Default: ruleConfig{true, 30, 600, 0},
	},
	{
		Name: "admin_burst", Title: "Burst of admin actions", Severity: "medium", Subject: "account", Unit: "admin actions",
		Description: "Many administrative actions by one account in a short time.",
		Match:       func(e *event) bool { return e.Type == "admin.action" }, Where: "type = 'admin.action'", Measure: "count(*)",
		Default: ruleConfig{true, 20, 600, 0},
	},
	{
		Name: "sensitive_admin_action", Title: "Sensitive admin action", Severity: "high", Subject: "account", Unit: "sensitive admin actions",
		Description: "An administrative action the app marked high or critical (role changes, disabling 2FA for others, bulk exports).",
		Match: func(e *event) bool {
			return e.Type == "admin.action" && severityRank(e.Severity) >= severityRank("high")
		},
		Where: "type = 'admin.action' AND severity IN ('high', 'critical')", Measure: "count(*)",
		Default: ruleConfig{true, 1, 600, 0},
	},
	{
		Name: "sdk_detection", Title: "Detected by the SDK", Subject: "ip", Unit: "SDK detections",
		Description: "A rule of the SDK tripped in the app (detection.* events); the SDK blocked locally in enforce mode.",
		Match:       func(e *event) bool { return strings.HasPrefix(e.Type, "detection.") },
		Where:       "type LIKE 'detection.%'", Measure: "count(*)",
		Default: ruleConfig{true, 1, 600, 0},
	},
}

const maxChecks = 100 // rule evaluations per batch

type check struct {
	rule                  *platformRule
	kind, subject, column string
	ev                    *event // the latest matching event of the batch
	n                     int    // matching events of the batch
}

// subjectOf returns the subject a rule tracks for e, or "" when e has none.
func (r *platformRule) subjectOf(e *event) (kind, subject, column string) {
	kind = r.Subject
	if r.Name == "sdk_detection" {
		var a struct {
			SubjectKind string `json:"subjectKind"`
		}
		_ = json.Unmarshal(e.Attributes, &a)
		if a.SubjectKind == "user" || a.SubjectKind == "account" || !e.IP.IsValid() {
			kind = "account"
		}
	}
	if kind == "ip" {
		return kind, e.IPHash, "ip_hash"
	}
	subject, column = e.account()
	return "account", subject, column
}

func (m *Module) detect(ctx context.Context, org kernel.Org, proj kernel.Project, events []*event) error {
	checks := map[string]*check{}
	var order []string
	for _, e := range events {
		for _, r := range platformRules {
			if !r.Match(e) {
				continue
			}
			kind, subject, column := r.subjectOf(e)
			if subject == "" {
				continue
			}
			key := r.Name + "|" + kind + "|" + subject
			c := checks[key]
			if c == nil {
				if len(checks) >= maxChecks {
					continue // ponytail: later subjects of a huge mixed batch wait for their next event
				}
				c = &check{rule: r, kind: kind, subject: subject, column: column}
				checks[key] = c
				order = append(order, key)
			}
			c.ev, c.n = e, c.n+1
		}
	}
	if len(checks) == 0 {
		return nil
	}
	s, err := m.settings(ctx, m.deps.Pool, proj.ID)
	if err != nil {
		return err
	}
	rules := mergeRules(s.Rules)
	for _, key := range order {
		c := checks[key]
		cfg := rules[c.rule.Name]
		if !cfg.Enabled || cfg.Limit < 1 || cfg.WindowSeconds < 1 {
			continue
		}
		if err := m.evaluate(ctx, org, proj, s, c, cfg); err != nil {
			return fmt.Errorf("rule %s: %w", c.rule.Name, err)
		}
	}
	return nil
}

// filter is the WHERE clause selecting a check's events in its window ($1 org, $2 subject, $3 since).
func (c *check) filter() string {
	return `org_id = $1 AND ` + c.column + ` = $2 AND timestamp > $3 AND (` + c.rule.Where + `)`
}

func (c *check) args(orgID string, cfg ruleConfig) []any {
	a := []any{orgID, c.subject, time.Now().Add(-time.Duration(cfg.WindowSeconds) * time.Second)}
	if strings.Contains(c.rule.Measure, "$4") {
		a = append(a, c.ev.Country, c.ev.ID)
	}
	return a
}

func (m *Module) evaluate(ctx context.Context, org kernel.Org, proj kernel.Project, s policySettings, c *check, cfg ruleConfig) error {
	var measured, count int
	var projects []string
	var first, last time.Time
	if err := m.deps.Pool.QueryRow(ctx, `SELECT `+c.rule.Measure+`, count(*), COALESCE(array_agg(DISTINCT project_id::text), '{}'),
		COALESCE(min(timestamp), now()), COALESCE(max(timestamp), now()) FROM security.events WHERE `+c.filter(),
		c.args(org.ID, cfg)...).Scan(&measured, &count, &projects, &first, &last); err != nil {
		return fmt.Errorf("measure: %w", err)
	}
	if measured < cfg.Limit {
		return nil
	}
	sev := c.rule.Severity
	if sev == "" {
		sev = c.ev.Severity
		if severityRank(sev) < severityRank("medium") {
			sev = "medium"
		}
	}
	title := c.rule.Title
	if c.rule.Name == "sdk_detection" {
		title = "SDK: " + strings.ReplaceAll(strings.TrimPrefix(c.ev.Type, "detection."), "_", " ")
	}
	ip := ""
	if c.kind == "ip" && c.ev.IP.IsValid() {
		ip = c.ev.IP.String()
	}
	details := map[string]any{"measured": measured, "limit": cfg.Limit, "windowSeconds": cfg.WindowSeconds, "unit": c.rule.Unit}
	var findingID string
	var inserted bool
	var auto *autoBlock
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var suppressed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM security.findings WHERE org_id = $1 AND rule = $2 AND subject_kind = $3
			AND subject = $4 AND ((status = 'false_positive' AND status_changed_at > now() - interval '24 hours')
				OR (status = 'resolved' AND status_changed_at > now() - interval '30 minutes')))`,
			org.ID, c.rule.Name, c.kind, c.subject).Scan(&suppressed); err != nil {
			return fmt.Errorf("suppression: %w", err)
		}
		if suppressed {
			return nil
		}
		if err := tx.QueryRow(ctx, `INSERT INTO security.findings AS f (org_id, project_id, rule, severity, title, subject_kind, subject, ip,
				country, projects, details, event_count, first_seen, last_seen)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::uuid[], $11, $12, $13, $14)
			ON CONFLICT (org_id, rule, subject_kind, subject) WHERE status IN ('open', 'acknowledged') DO UPDATE SET
				last_seen = GREATEST(f.last_seen, EXCLUDED.last_seen),
				severity = CASE WHEN array_position($15::text[], EXCLUDED.severity) > array_position($15::text[], f.severity)
					THEN EXCLUDED.severity ELSE f.severity END,
				projects = ARRAY(SELECT DISTINCT unnest(f.projects || EXCLUDED.projects)),
				ip = CASE WHEN EXCLUDED.ip <> '' THEN EXCLUDED.ip ELSE f.ip END,
				country = CASE WHEN EXCLUDED.country <> '' THEN EXCLUDED.country ELSE f.country END,
				details = EXCLUDED.details, event_count = f.event_count + $16
			RETURNING id::text, xmax = 0`,
			org.ID, proj.ID, c.rule.Name, sev, title, c.kind, c.subject, ip, c.ev.Country, projects, details, count,
			first, last, severities, c.n).Scan(&findingID, &inserted); err != nil {
			return fmt.Errorf("upsert finding: %w", err)
		}
		// Evidence: the newest matching events, up to 200 per finding ($4: the filter never uses the measure's extra args).
		if _, err := tx.Exec(ctx, `INSERT INTO security.finding_events (finding_id, event_id, project_id, timestamp, event)
			SELECT $4::uuid, id, project_id, timestamp, `+snapshotSQL+` FROM security.events WHERE `+c.filter()+`
			ORDER BY timestamp DESC LIMIT LEAST(50, 200 - (SELECT count(*) FROM security.finding_events WHERE finding_id = $4::uuid))
			ON CONFLICT DO NOTHING`, append(c.args(org.ID, cfg)[:3], findingID)...); err != nil {
			return fmt.Errorf("evidence: %w", err)
		}
		if !inserted {
			return nil
		}
		var err error
		auto, err = m.autoBlock(ctx, tx, s, proj, findingID, sev, title, c, ip)
		return err
	})
	if err != nil {
		return err
	}
	if inserted {
		m.notifyFinding(ctx, org, proj, findingID, auto != nil)
	}
	if auto != nil {
		m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.action.created", OrgID: org.ID, ProjectID: proj.ID,
			TargetType: "action", TargetID: auto.id, Meta: map[string]any{"type": "block", "kind": auto.kind, "automatic": true,
				"finding": findingID, "minutes": s.AutoBlockMinutes}})
	}
	return nil
}

type autoBlock struct{ id, kind string }

// autoBlock blocks the subject of a new high or critical finding for autoBlockMinutes when the
// project opted in (enforce mode and auto block on). Temporary and revocable by design: a
// detection alone never justifies an irreversible action.
func (m *Module) autoBlock(ctx context.Context, tx pgx.Tx, s policySettings, proj kernel.Project, findingID, sev, title string, c *check, ip string) (*autoBlock, error) {
	if s.Mode != "enforce" || !s.AutoBlock || severityRank(sev) < severityRank("high") {
		return nil, nil
	}
	kind, value := "account", c.subject
	if c.kind == "ip" {
		if ip == "" {
			return nil, nil
		}
		kind, value = "ip", ip
	}
	var id string
	// One active block per subject: another finding on an already blocked subject adds none.
	err := tx.QueryRow(ctx, `INSERT INTO security.actions (project_id, finding_id, type, kind, value, reason, automatic, expires_at)
		SELECT $1, $2, 'block', $3, $4, $5, true, now() + make_interval(mins => $6)
		WHERE NOT EXISTS (SELECT 1 FROM security.actions WHERE project_id = $1 AND type = 'block' AND kind = $3 AND value = $4
			AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))
		RETURNING id::text`, proj.ID, findingID, kind, value, "Automatic: "+title, s.AutoBlockMinutes).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auto block: %w", err)
	}
	if err := bumpPolicy(ctx, tx, proj.ID); err != nil {
		return nil, err
	}
	return &autoBlock{id, kind}, nil
}

// bumpPolicy increments the project's policy version (creating the row with defaults).
func bumpPolicy(ctx context.Context, tx pgx.Tx, projectID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO security.policies (project_id) VALUES ($1)
		ON CONFLICT (project_id) DO UPDATE SET version = security.policies.version + 1, updated_at = now()`, projectID); err != nil {
		return fmt.Errorf("bump policy: %w", err)
	}
	return nil
}

// snapshotSQL is an events row as the API's eventJSON (evidence snapshots).
const snapshotSQL = `jsonb_build_object('id', id, 'projectId', project_id, 'timestamp', timestamp, 'type', type, 'outcome', outcome,
	'severity', severity, 'actorId', actor_id, 'emailHash', email_hash, 'ip', COALESCE(host(ip), ''), 'ipHash', ip_hash,
	'country', country, 'client', client, 'method', method, 'route', route, 'status', status, 'service', service,
	'environment', environment, 'attributes', attributes)`
