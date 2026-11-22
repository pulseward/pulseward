package security

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Alerts: a rule per project sends every new finding at or above its minimum severity to its
// webhook targets. New findings write one security.alert_deliveries row per target inside the
// detection transaction (an outbox); runAlerts sends them with retries. Same patterns as the
// Errors alerts (sealed URLs, safehttp, 5 attempts with backoff), own copy: modules do not share code.
// Alerts never carry the IP or account of the subject, only the finding link.

type alertConfig struct {
	key     []byte       // nil without PULSEWARD_SECRET_KEY: rules cannot be saved
	client  *http.Client // safehttp; tests swap it
	baseURL string
}

var newAlertClient = func() *http.Client { return safehttp.NewClient(nil) }

func loadAlertConfig() alertConfig {
	c := alertConfig{client: newAlertClient(), baseURL: strings.TrimSuffix(os.Getenv("PULSEWARD_BASE_URL"), "/")}
	if master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY")); err == nil && len(master) == 32 {
		h := hmac.New(sha256.New, master)
		h.Write([]byte("pulseward/security/webhook-url"))
		c.key = h.Sum(nil)
	}
	return c
}

func (c *alertConfig) gcm() (cipher.AEAD, error) {
	if c.key == nil {
		return nil, errors.New("PULSEWARD_SECRET_KEY is not set")
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (c *alertConfig) seal(plain string) (string, error) {
	g, err := c.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (c *alertConfig) open(sealed string) (string, error) {
	g, err := c.gcm()
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(b) < g.NonceSize() {
		return "", errors.New("invalid sealed URL")
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	return string(plain), err
}

type alertTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"` // slack | discord | teams | googlechat | generic
	Host string `json:"host"`
	URL  string `json:"url"` // sealed
}

var targetTypes = []string{"slack", "discord", "teams", "googlechat", "generic"}

type alertPayload struct {
	Event   string       `json:"event"` // finding.new | test
	Rule    string       `json:"rule"`  // alert rule name
	Finding alertFinding `json:"finding"`
	Project string       `json:"project"`
	Org     string       `json:"org"`
}

type alertFinding struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Rule        string    `json:"rule"`
	Severity    string    `json:"severity"`
	SubjectKind string    `json:"subjectKind"`
	Country     string    `json:"country"`
	EventCount  int       `json:"eventCount"`
	FirstSeen   time.Time `json:"firstSeen"`
	URL         string    `json:"url"` // "" without PULSEWARD_BASE_URL
}

func (c *alertConfig) findingURL(org, project, id string) string {
	if c.baseURL == "" {
		return ""
	}
	return c.baseURL + "/" + org + "/" + project + "/security/findings/" + id
}

// enqueueAlerts writes the deliveries of a new finding (inside the detection transaction).
func (m *Module) enqueueAlerts(ctx context.Context, tx pgx.Tx, org kernel.Org, proj kernel.Project, findingID string) error {
	rows, _ := tx.Query(ctx, `SELECT id::text, name, min_severity, targets FROM security.alert_rules WHERE project_id = $1 AND enabled`, proj.ID)
	type rule struct {
		ID, Name, MinSeverity string
		Targets               []alertTarget
	}
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rule])
	if err != nil || len(rules) == 0 {
		return err
	}
	p := alertPayload{Event: "finding.new", Project: proj.Slug, Org: org.Slug}
	f := &p.Finding
	if err := tx.QueryRow(ctx, `SELECT id::text, title, rule, severity, subject_kind, country, event_count, first_seen
		FROM security.findings WHERE id = $1`, findingID).Scan(&f.ID, &f.Title, &f.Rule, &f.Severity, &f.SubjectKind, &f.Country,
		&f.EventCount, &f.FirstSeen); err != nil {
		return fmt.Errorf("load finding: %w", err)
	}
	f.URL = m.alerts.findingURL(org.Slug, proj.Slug, f.ID)
	for _, r := range rules {
		if severityRank(f.Severity) < severityRank(r.MinSeverity) {
			continue
		}
		p.Rule = r.Name
		for _, t := range r.Targets {
			if _, err := tx.Exec(ctx, `INSERT INTO security.alert_deliveries (project_id, rule_id, finding_id, target_id, target_type,
				target_host, trigger, payload) VALUES ($1, $2, $3, $4, $5, $6, 'finding', $7)`, proj.ID, r.ID, findingID, t.ID, t.Type, t.Host, p); err != nil {
				return fmt.Errorf("insert delivery: %w", err)
			}
		}
	}
	return nil
}

var severityColor = map[string]int{"critical": 0xE5484D, "high": 0xE5484D, "medium": 0xF5A623, "low": 0x8B8D98, "info": 0x8B8D98}

// formatAlert renders p for a target type. Text from events is escaped per format.
func formatAlert(typ string, p alertPayload) ([]byte, error) {
	f := p.Finding
	head := "Security finding in " + p.Project
	if p.Event == "test" {
		head = "Test alert from Pulseward Security"
	}
	title := strings.ToUpper(f.Severity[:1]) + f.Severity[1:] + ": " + f.Title
	facts := [][2]string{{"Rule", f.Rule}, {"Subject", f.SubjectKind}, {"Country", f.Country}, {"Events", strconv.Itoa(f.EventCount)}}
	var v any
	switch typ {
	case "generic":
		v = p
	case "slack", "googlechat":
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
		line := "*" + esc(title) + "*"
		if f.URL != "" {
			line = "<" + f.URL + "|" + esc(title) + ">"
		}
		var ctx []string
		for _, x := range facts {
			if x[1] != "" {
				ctx = append(ctx, x[0]+": "+esc(x[1]))
			}
		}
		v = map[string]any{"text": esc(head) + "\n" + line + "\n" + strings.Join(ctx, " · ")}
	case "discord":
		var fields []any
		for _, x := range facts {
			if x[1] != "" {
				fields = append(fields, map[string]any{"name": x[0], "value": x[1], "inline": true})
			}
		}
		embed := map[string]any{"title": title, "color": severityColor[f.Severity], "fields": fields, "footer": map[string]any{"text": head}}
		if f.URL != "" {
			embed["url"] = f.URL
		}
		v = map[string]any{"content": head, "embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
	case "teams":
		md := strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "*", `\*`, "_", `\_`, "<", "&lt;", ">", "&gt;").Replace
		var fs []any
		for _, x := range facts {
			if x[1] != "" {
				fs = append(fs, map[string]any{"title": x[0], "value": md(x[1])})
			}
		}
		card := map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4",
			"body": []any{
				map[string]any{"type": "TextBlock", "text": md(head), "isSubtle": true, "wrap": true},
				map[string]any{"type": "TextBlock", "text": md(title), "weight": "Bolder", "size": "Medium", "wrap": true},
				map[string]any{"type": "FactSet", "facts": fs},
			}}
		if f.URL != "" {
			card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open finding", "url": f.URL}}
		}
		v = map[string]any{"type": "message", "attachments": []any{map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card}}}
	default:
		return nil, fmt.Errorf("unknown target type %q", typ)
	}
	return json.Marshal(v)
}

var errPermanent = errors.New("permanent")

// send posts p to t. Errors never contain the URL (it may embed a secret).
func (m *Module) send(ctx context.Context, t alertTarget, p alertPayload) error {
	u, err := m.alerts.open(t.URL)
	if err != nil {
		return fmt.Errorf("%w: cannot decrypt the webhook URL (was PULSEWARD_SECRET_KEY changed?)", errPermanent)
	}
	body, err := formatAlert(t.Type, p)
	if err != nil {
		return fmt.Errorf("%w: %v", errPermanent, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: invalid webhook URL", errPermanent)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Pulseward-Alerts/1")
	res, err := m.alerts.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, safehttp.ErrBlocked) {
			return fmt.Errorf("%w: the webhook resolves to a private or local address", errPermanent)
		}
		if ue != nil && ue.Timeout() {
			return errors.New("timed out")
		}
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return nil
}

const (
	alertPoll        = 2 * time.Second
	alertBatch       = 20
	alertMaxAttempts = 5
	alertLease       = 2 * time.Minute
	alertHistory     = 7 * 24 * time.Hour
)

func alertBackoff(n int) time.Duration { return 30 * time.Second << (2 * (n - 1)) }

func (m *Module) runAlerts(ctx context.Context) {
	t := time.NewTicker(alertPoll)
	defer t.Stop()
	var cleaned time.Time
	for {
		if err := m.deliverDue(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("deliver security alerts", "err", err)
		}
		if time.Since(cleaned) > time.Hour {
			if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM security.alert_deliveries WHERE created_at < $1 AND status <> 'pending'`,
				time.Now().Add(-alertHistory)); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("security alert history cleanup", "err", err)
			}
			cleaned = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// deliverDue claims due deliveries (lease: the claim pushes next_attempt_at out, so a crashed
// worker's rows come back) and sends each batch concurrently.
func (m *Module) deliverDue(ctx context.Context) error {
	for {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE security.alert_deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT x.id, r.targets FROM security.alert_deliveries x LEFT JOIN security.alert_rules r ON r.id = x.rule_id
				WHERE x.status = 'pending' AND x.next_attempt_at <= now() ORDER BY x.next_attempt_at LIMIT $2 FOR UPDATE OF x SKIP LOCKED) c
			WHERE d.id = c.id RETURNING d.id::text, d.target_id, d.payload, d.attempts, COALESCE(c.targets, '[]')`, alertLease, alertBatch)
		type job struct {
			ID, Target string
			Payload    alertPayload
			Attempts   int
			Targets    []alertTarget
		}
		jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
		if err != nil {
			return fmt.Errorf("claim deliveries: %w", err)
		}
		done := make(chan struct{}, len(jobs))
		for _, j := range jobs {
			go func() {
				defer func() { done <- struct{}{} }()
				err := fmt.Errorf("%w: the target was removed from the rule", errPermanent)
				if i := slices.IndexFunc(j.Targets, func(t alertTarget) bool { return t.ID == j.Target }); i >= 0 {
					err = m.send(ctx, j.Targets[i], j.Payload)
				}
				m.finish(ctx, j.ID, j.Attempts, err)
			}()
		}
		for range jobs {
			<-done
		}
		if len(jobs) < alertBatch || ctx.Err() != nil {
			return nil
		}
	}
}

func (m *Module) finish(ctx context.Context, id string, attempts int, err error) {
	ctx = context.WithoutCancel(ctx)
	var dbErr error
	switch {
	case err == nil:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE security.alert_deliveries SET status = 'sent', sent_at = now(), last_error = '' WHERE id = $1`, id)
	case attempts >= alertMaxAttempts || errors.Is(err, errPermanent):
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE security.alert_deliveries SET status = 'failed', last_error = $2 WHERE id = $1`, id, errText(err))
	default:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE security.alert_deliveries SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, alertBackoff(attempts), errText(err))
	}
	if dbErr != nil {
		m.deps.Log.Error("record security alert delivery", "delivery", id, "err", dbErr)
	}
}

func errText(err error) string {
	return cut(strings.TrimPrefix(err.Error(), errPermanent.Error()+": "), 300)
}

// Alert rule API (security.settings.manage), per project. Webhook URLs are write-only.
//
//	GET    /alerts/rules                  -> {rules: AlertRule[]}
//	POST   /alerts/rules       RuleInput  -> 201 {rule}     audit security.alert_rule.created
//	PUT    /alerts/rules/{id}  RuleInput  -> {rule}         audit security.alert_rule.updated
//	DELETE /alerts/rules/{id}             -> 204            audit security.alert_rule.deleted
//	POST   /alerts/test {ruleId?, name, targets} -> {results}  audit security.alert_rule.tested
//	GET    /alerts/deliveries             -> {deliveries} (the 50 most recent)
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "security.settings.manage"
	r.Project("GET", "/alerts/rules", perm, m.listRules)
	r.Project("POST", "/alerts/rules", perm, m.saveRule)
	r.Project("PUT", "/alerts/rules/{id}", perm, m.saveRule)
	r.Project("DELETE", "/alerts/rules/{id}", perm, m.deleteRule)
	r.Project("POST", "/alerts/test", perm, m.testTargets)
	r.Project("GET", "/alerts/deliveries", perm, m.listDeliveries)
}

type targetInput struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

type targetJSON struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Host string `json:"host"`
}

type alertRule struct {
	ID          string
	Name        string
	Enabled     bool
	MinSeverity string
	Targets     []alertTarget
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const ruleCols = `id::text, name, enabled, min_severity, targets, created_at, updated_at`

func (r *alertRule) json() map[string]any {
	ts := make([]targetJSON, len(r.Targets))
	for i, t := range r.Targets {
		ts[i] = targetJSON{t.ID, t.Type, t.Host}
	}
	return map[string]any{"id": r.ID, "name": r.Name, "enabled": r.Enabled, "minSeverity": r.MinSeverity, "targets": ts,
		"createdAt": r.CreatedAt, "updatedAt": r.UpdatedAt}
}

func (r *alertRule) meta() map[string]any {
	targets := make([]string, len(r.Targets))
	for i, t := range r.Targets {
		targets[i] = t.Type + " " + t.Host
	}
	return map[string]any{"name": r.Name, "enabled": r.Enabled, "minSeverity": r.MinSeverity, "targets": targets}
}

var (
	errRuleNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Alert rule not found.")
	errNoKey        = kernel.Errorf(http.StatusServiceUnavailable, "no_secret_key", "Set PULSEWARD_SECRET_KEY to store webhook URLs.")
)

func (m *Module) resolveTargets(in []targetInput, existing []alertTarget, bad map[string]string) ([]alertTarget, error) {
	if len(in) == 0 {
		bad["targets"] = "add at least one webhook"
	} else if len(in) > 5 {
		bad["targets"] = "at most 5 webhooks"
	}
	out := make([]alertTarget, 0, len(in))
	for i, t := range in {
		f := "targets." + strconv.Itoa(i) + "."
		if !slices.Contains(targetTypes, t.Type) {
			bad[f+"type"] = "must be slack, discord, teams, googlechat or generic"
		}
		var cur *alertTarget
		if t.ID != "" {
			j := slices.IndexFunc(existing, func(x alertTarget) bool { return x.ID == t.ID })
			if j < 0 {
				bad[f+"id"] = "is not a webhook of this rule"
				continue
			}
			cur = &existing[j]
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
			id := strings.ToLower(rand.Text()[:12])
			if cur != nil {
				id = cur.ID
			}
			out = append(out, alertTarget{ID: id, Type: t.Type, Host: pu.Hostname(), URL: sealed})
		}
	}
	return out, nil
}

func (m *Module) loadRule(ctx context.Context, id string) (alertRule, error) {
	if !uuidRe.MatchString(id) {
		return alertRule{}, errRuleNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+ruleCols+` FROM security.alert_rules WHERE project_id = $1 AND id = $2`, kernel.ProjectFrom(ctx).ID, id)
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errRuleNotFound
	}
	if err != nil {
		return r, fmt.Errorf("load rule: %w", err)
	}
	return r, nil
}

func (m *Module) listRules(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+ruleCols+` FROM security.alert_rules WHERE project_id = $1 ORDER BY name, id`,
		kernel.ProjectFrom(r.Context()).ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}
	out := make([]map[string]any, len(rules))
	for i := range rules {
		out[i] = rules[i].json()
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"rules": out})
	return nil
}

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
	var in struct {
		Name        string        `json:"name"`
		Enabled     bool          `json:"enabled"`
		MinSeverity string        `json:"minSeverity"`
		Targets     []targetInput `json:"targets"`
	}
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
	if !slices.Contains(severities, in.MinSeverity) {
		bad["minSeverity"] = "must be info, low, medium, high or critical"
	}
	targets, err := m.resolveTargets(in.Targets, cur.Targets, bad)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var rows pgx.Rows
	action, status := "security.alert_rule.created", http.StatusCreated
	if cur.ID == "" {
		rows, _ = m.deps.Pool.Query(ctx, `INSERT INTO security.alert_rules (project_id, name, enabled, min_severity, targets)
			VALUES ($1, $2, $3, $4, $5) RETURNING `+ruleCols, p.ID, in.Name, in.Enabled, in.MinSeverity, targets)
	} else {
		action, status = "security.alert_rule.updated", http.StatusOK
		rows, _ = m.deps.Pool.Query(ctx, `UPDATE security.alert_rules SET name = $2, enabled = $3, min_severity = $4, targets = $5,
			updated_at = now() WHERE project_id = $1 AND id = $6 RETURNING `+ruleCols, p.ID, in.Name, in.Enabled, in.MinSeverity, targets, cur.ID)
	}
	rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alertRule])
	if errors.Is(err, pgx.ErrNoRows) {
		return errRuleNotFound
	}
	if err != nil {
		return fmt.Errorf("save rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: p.OrgID, ProjectID: p.ID, TargetType: "alert_rule", TargetID: rule.ID, Meta: rule.meta()})
	kernel.WriteJSON(w, status, map[string]any{"rule": rule.json()})
	return nil
}

func (m *Module) deleteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rule, err := m.loadRule(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM security.alert_rules WHERE project_id = $1 AND id = $2`, p.ID, rule.ID); err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.alert_rule.deleted", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "alert_rule", TargetID: rule.ID, Meta: rule.meta()})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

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
	payload := alertPayload{Event: "test", Rule: cut(strings.TrimSpace(in.Name), 100), Project: p.Slug, Org: org.Slug,
		Finding: alertFinding{Title: "Brute force on an account (test)", Rule: "brute_force_account", Severity: "high", SubjectKind: "account",
			EventCount: 12, FirstSeen: time.Now().UTC()}}
	if m.alerts.baseURL != "" {
		payload.Finding.URL = m.alerts.baseURL + "/" + org.Slug + "/" + p.Slug + "/security/findings"
	}
	var ruleID *string
	if cur.ID != "" {
		ruleID = &cur.ID
	}
	type result struct {
		TargetID string `json:"targetId"`
		Type     string `json:"type"`
		Host     string `json:"host"`
		OK       bool   `json:"ok"`
		Error    string `json:"error,omitempty"`
	}
	results := make([]result, len(targets))
	for i, t := range targets { // ponytail: sequential, at most 5 targets
		err := m.send(ctx, t, payload)
		res, status := result{TargetID: t.ID, Type: t.Type, Host: t.Host, OK: err == nil}, "sent"
		if err != nil {
			res.Error, status = errText(err), "failed"
		}
		results[i] = res
		if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO security.alert_deliveries (project_id, rule_id, target_id, target_type, target_host,
			trigger, payload, status, attempts, last_error, sent_at) VALUES ($1, $2, $3, $4, $5, 'test', $6, $7, 1, $8,
			CASE WHEN $7 = 'sent' THEN now() END)`, p.ID, ruleID, t.ID, t.Type, t.Host, payload, status, res.Error); err != nil {
			return fmt.Errorf("record test delivery: %w", err)
		}
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "security.alert_rule.tested", OrgID: p.OrgID, ProjectID: p.ID, TargetType: "alert_rule",
		TargetID: cur.ID, Meta: (&alertRule{Name: payload.Rule, Targets: targets}).meta()})
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
	return nil
}

func (m *Module) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	type delivery struct {
		ID           string     `json:"id"`
		RuleName     *string    `json:"ruleName"`
		FindingID    *string    `json:"findingId"`
		FindingTitle *string    `json:"findingTitle"`
		Trigger      string     `json:"trigger"`
		TargetType   string     `json:"targetType"`
		TargetHost   string     `json:"targetHost"`
		Status       string     `json:"status"`
		Attempts     int        `json:"attempts"`
		LastError    string     `json:"lastError"`
		CreatedAt    time.Time  `json:"createdAt"`
		SentAt       *time.Time `json:"sentAt"`
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT d.id::text, r.name, d.finding_id::text, f.title, d.trigger, d.target_type, d.target_host,
		d.status, d.attempts, d.last_error, d.created_at, d.sent_at
		FROM security.alert_deliveries d LEFT JOIN security.alert_rules r ON r.id = d.rule_id LEFT JOIN security.findings f ON f.id = d.finding_id
		WHERE d.project_id = $1 ORDER BY d.created_at DESC, d.id DESC LIMIT 50`, kernel.ProjectFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery])
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": list})
	return nil
}
