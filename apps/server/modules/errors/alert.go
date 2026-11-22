package errors

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Alerts: rules per project fire on a new issue, a regression (a resolved issue gets a new event)
// or more than N events of an issue in M minutes, optionally only for one environment and a
// minimum level. Ingestion writes one errors.alert_deliveries row per webhook target inside its
// transaction (an outbox: alerts never slow down or fail ingestion); the worker in alert_deliver.go
// sends them. New and regression fire once per occurrence (a regression needs someone to resolve
// the issue first); frequency fires at most once per issue and rule per cooldown (default 30
// minutes). Ignored issues never alert.
//
// Webhook URLs often embed a secret (Slack, Discord, Teams): they are sealed with AES-GCM under
// a key derived from PULSEWARD_SECRET_KEY, never returned by the API and never logged.
// Dashboard links use PULSEWARD_BASE_URL.

type alertConfig struct {
	key     []byte       // nil when PULSEWARD_SECRET_KEY is missing: rules cannot be saved
	client  *http.Client // safehttp; tests swap it for one that may reach httptest servers
	baseURL string
}

// newAlertClient builds the webhook client; tests replace it to reach httptest servers on loopback.
var newAlertClient = func() *http.Client { return safehttp.NewClient(nil) }

func loadAlertConfig() alertConfig {
	c := alertConfig{client: newAlertClient(), baseURL: strings.TrimSuffix(os.Getenv("PULSEWARD_BASE_URL"), "/")}
	// ponytail: read here because kernel.Deps carries no secret; auth validates the same variable at startup.
	if master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY")); err == nil && len(master) == 32 {
		h := hmac.New(sha256.New, master)
		h.Write([]byte("pulseward/errors/webhook-url"))
		c.key = h.Sum(nil)
	}
	return c
}

var errNoSecretKey = stderrors.New("PULSEWARD_SECRET_KEY is not set")

func (c *alertConfig) seal(plain string) (string, error) {
	if c.key == nil {
		return "", errNoSecretKey
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (c *alertConfig) open(sealed string) (string, error) {
	if c.key == nil {
		return "", errNoSecretKey
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(b) < gcm.NonceSize() {
		return "", stderrors.New("sealed URL too short")
	}
	plain, err := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], nil)
	return string(plain), err
}

// alertTarget is stored in errors.alert_rules.targets. URL is sealed and never leaves the server.
type alertTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"` // slack | discord | teams | googlechat | generic
	Host string `json:"host"`
	URL  string `json:"url"`
}

type alertRule struct {
	ID              string
	Name            string
	Enabled         bool
	OnNew           bool
	OnRegression    bool
	FreqCount       *int
	FreqMinutes     *int
	Environment     string
	MinLevel        string
	CooldownMinutes int
	Targets         []alertTarget
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const ruleCols = `id::text, name, enabled, on_new, on_regression, freq_count, freq_minutes, environment, min_level,
	cooldown_minutes, targets, created_at, updated_at`

var levelRank = map[string]int{"debug": 0, "info": 1, "warning": 2, "error": 3, "fatal": 4}

// match returns the trigger of r that an event fires: "new", "regression", "frequency" (the event
// count still has to be checked) or "". prev is the issue's status before the event ("" = new issue).
func (r *alertRule) match(prev, env, level string) string {
	if prev == "ignored" || r.Environment != "" && r.Environment != env ||
		r.MinLevel != "" && levelRank[level] < levelRank[r.MinLevel] {
		return ""
	}
	switch {
	case prev == "" && r.OnNew:
		return "new"
	case prev == "resolved" && r.OnRegression:
		return "regression"
	case r.FreqCount != nil:
		return "frequency"
	}
	return ""
}

// alertPayload is the generic webhook body; the other target types are formatted from it.
type alertPayload struct {
	Event       string     `json:"event"` // issue.new | issue.regression | issue.frequency | test
	Rule        string     `json:"rule"`
	Issue       alertIssue `json:"issue"`
	Project     string     `json:"project"` // slug
	Org         string     `json:"org"`     // slug
	Environment string     `json:"environment"`
}

type alertIssue struct {
	Number     int64     `json:"number"`
	ShortID    string    `json:"shortId"`
	Title      string    `json:"title"`
	Culprit    string    `json:"culprit"`
	Level      string    `json:"level"`
	Status     string    `json:"status"`
	URL        string    `json:"url"` // "" without PULSEWARD_BASE_URL
	FirstSeen  time.Time `json:"firstSeen"`
	LastSeen   time.Time `json:"lastSeen"`
	EventCount int64     `json:"eventCount"`
}

func (c *alertConfig) issueURL(org, project string, number int64) string {
	if c.baseURL == "" {
		return ""
	}
	return c.baseURL + "/" + org + "/" + project + "/errors/issues/" + strconv.FormatInt(number, 10)
}

// enqueueAlerts writes the deliveries the stored event triggers. It runs inside the ingest
// transaction, in a savepoint: a failure is logged and rolled back without losing the event.
func (m *Module) enqueueAlerts(ctx context.Context, tx pgx.Tx, issueID, prev string, ev *Event) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		m.deps.Log.Error("enqueue alerts", "issue", issueID, "err", err)
		return
	}
	if err = m.enqueue(ctx, sp, issueID, prev, ev); err == nil {
		err = sp.Commit(ctx)
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		m.deps.Log.Error("enqueue alerts", "issue", issueID, "err", err)
	}
}

func (m *Module) enqueue(ctx context.Context, tx pgx.Tx, issueID, prev string, ev *Event) error {
	org, proj := kernel.OrgFrom(ctx), kernel.ProjectFrom(ctx)
	// ponytail: one indexed query per event; cache rules per project if ingestion gets hot.
	rows, _ := tx.Query(ctx, `SELECT `+ruleCols+` FROM errors.alert_rules WHERE project_id = $1 AND enabled`, proj.ID)
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alertRule])
	if err != nil {
		return fmt.Errorf("load rules: %w", err)
	}
	var p *alertPayload
	for _, r := range rules {
		trig := r.match(prev, ev.Environment, ev.Level)
		if trig == "frequency" {
			// Skips the count while the rule is cooling down for this issue; the count reads at most
			// N+1 index entries (events_issue_idx). timestamp is the SDK clock, clamped to now.
			var hot bool
			if err := tx.QueryRow(ctx, `SELECT CASE
					WHEN EXISTS (SELECT 1 FROM errors.alert_state WHERE rule_id = $1 AND issue_id = $2
						AND fired_at > now() - make_interval(mins => $3)) THEN false
					ELSE (SELECT count(*) FROM (SELECT 1 FROM errors.events WHERE issue_id = $2
						AND timestamp > now() - make_interval(mins => $4) LIMIT $5) x) >= $5 END`,
				r.ID, issueID, r.CooldownMinutes, *r.FreqMinutes, *r.FreqCount+1).Scan(&hot); err != nil {
				return fmt.Errorf("count events: %w", err)
			}
			if !hot {
				trig = ""
			}
		}
		if trig == "" {
			continue
		}
		if trig == "frequency" {
			tag, err := tx.Exec(ctx, `INSERT INTO errors.alert_state (rule_id, issue_id, fired_at) VALUES ($1, $2, now())
				ON CONFLICT (rule_id, issue_id) DO UPDATE SET fired_at = now()
				WHERE errors.alert_state.fired_at <= now() - make_interval(mins => $3)`, r.ID, issueID, r.CooldownMinutes)
			if err != nil {
				return fmt.Errorf("claim cooldown: %w", err)
			}
			if tag.RowsAffected() == 0 {
				continue // cooling down
			}
		}
		if p == nil {
			p = &alertPayload{Project: proj.Slug, Org: org.Slug, Environment: ev.Environment}
			i := &p.Issue
			if err := tx.QueryRow(ctx, `SELECT number, title, culprit, level, status, first_seen, last_seen, event_count
				FROM errors.issues WHERE id = $1`, issueID).Scan(&i.Number, &i.Title, &i.Culprit, &i.Level, &i.Status,
				&i.FirstSeen, &i.LastSeen, &i.EventCount); err != nil {
				return fmt.Errorf("load issue: %w", err)
			}
			i.ShortID = strings.ToUpper(proj.Slug) + "-" + strconv.FormatInt(i.Number, 10)
			i.URL = m.alerts.issueURL(org.Slug, proj.Slug, i.Number)
		}
		p.Event, p.Rule = "issue."+trig, r.Name
		payload, _ := json.Marshal(p)
		for _, t := range r.Targets {
			if _, err := tx.Exec(ctx, `INSERT INTO errors.alert_deliveries
				(project_id, rule_id, issue_id, target_id, target_type, target_host, trigger, payload)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, proj.ID, r.ID, issueID, t.ID, t.Type, t.Host, trig, payload); err != nil {
				return fmt.Errorf("insert delivery: %w", err)
			}
		}
	}
	return nil
}
