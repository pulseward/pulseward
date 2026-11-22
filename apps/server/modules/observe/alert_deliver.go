package observe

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
	"strconv"
	"strings"
	"time"

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
)

// Webhook delivery of alert notifications: an outbox (observe.alert_deliveries) drained by one
// worker per instance, claimed with a lease (SKIP LOCKED), retried with backoff.
// ponytail: seal/open and the claim loop mirror errors/alert*.go (modules must not import each
// other); move them into an internal package when a third module needs webhooks.

const (
	deliverPoll   = 2 * time.Second
	deliverBatch  = 20
	deliverMax    = 5
	deliverLease  = 2 * time.Minute
	deliverKeep   = 7 * 24 * time.Hour
	webhookPrefix = "pulseward/observe/webhook-url"
)

type alertConfig struct {
	key     []byte // nil without PULSEWARD_SECRET_KEY: rules with webhooks cannot be saved
	client  *http.Client
	baseURL string
}

// newAlertClient builds the webhook client (safehttp); tests swap it to reach httptest servers.
var newAlertClient = func() *http.Client { return safehttp.NewClient(nil) }

func loadAlertConfig() alertConfig {
	c := alertConfig{client: newAlertClient(), baseURL: strings.TrimSuffix(os.Getenv("PULSEWARD_BASE_URL"), "/")}
	if master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY")); err == nil && len(master) == 32 {
		h := hmac.New(sha256.New, master)
		h.Write([]byte(webhookPrefix))
		c.key = h.Sum(nil)
	}
	return c
}

var errNoSecretKey = errors.New("PULSEWARD_SECRET_KEY is not set")

func (c *alertConfig) gcm() (cipher.AEAD, error) {
	if c.key == nil {
		return nil, errNoSecretKey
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
		return "", errors.New("bad sealed URL")
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	return string(plain), err
}

// checkWebhook validates a webhook URL before it is stored (the dialer checks again on send).
func checkWebhook(raw string) error {
	if len(raw) > 2000 {
		return errors.New("is too long")
	}
	return safehttp.CheckURL(raw)
}

var eventLabel = map[string]string{"observe.alert.firing": "Alert firing", "observe.alert.resolved": "Alert resolved", "test": "Test alert"}

func fmtValue(v *float64) string {
	if v == nil {
		return "no data"
	}
	return strconv.FormatFloat(*v, 'g', 6, 64)
}

// formatAlert renders p for a target type.
func formatAlert(typ string, p AlertPayload) ([]byte, error) {
	what := p.Signal + " " + p.Agg
	if p.Metric != "" {
		what = p.Metric + " " + p.Agg
	}
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	head := eventLabel[p.Event] + ": " + p.Rule + " (" + p.Project + ")"
	line := fmt.Sprintf("%s over %d min = %s (threshold %s %s)", what, p.WindowMinutes, fmtValue(p.Value), p.Op, strconv.FormatFloat(p.Threshold, 'g', 6, 64))
	if p.Filters != "" {
		line += ", filters " + p.Filters
	}
	var v any
	switch typ {
	case "generic":
		v = p
	case "slack":
		text := "*" + esc(head) + "*\n" + esc(line)
		if p.URL != "" {
			text += "\n<" + p.URL + "|Open in Pulseward>"
		}
		v = map[string]any{"text": text}
	case "discord":
		text := "**" + head + "**\n" + line
		if p.URL != "" {
			text += "\n" + p.URL
		}
		v = map[string]any{"content": cut(text, 2000), "allowed_mentions": map[string]any{"parse": []string{}}}
	case "googlechat":
		text := "*" + esc(head) + "*\n" + esc(line)
		if p.URL != "" {
			text += "\n<" + p.URL + "|Open in Pulseward>"
		}
		v = map[string]any{"text": cut(text, 4000)}
	case "teams":
		md := strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "*", `\*`, "_", `\_`, "<", "&lt;", ">", "&gt;").Replace
		card := map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4",
			"body": []any{
				map[string]any{"type": "TextBlock", "text": md(head), "weight": "Bolder", "wrap": true},
				map[string]any{"type": "TextBlock", "text": md(line), "wrap": true},
			}}
		if p.URL != "" {
			card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open in Pulseward", "url": p.URL}}
		}
		v = map[string]any{"type": "message", "attachments": []any{map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card}}}
	default:
		return nil, fmt.Errorf("unknown target type %q", typ)
	}
	return json.Marshal(v)
}

func cut(s string, n int) string { return clean(s, n) }

var errPermanent = errors.New("permanent")

// send posts p to t. Errors never contain the URL (it may embed a secret).
func (m *Module) send(ctx context.Context, t alertTarget, p AlertPayload) error {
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
			err = ue.Err // url.Error includes the URL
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

func (m *Module) runDeliveries(ctx context.Context) {
	t := time.NewTicker(deliverPoll)
	defer t.Stop()
	var cleaned time.Time
	for {
		if err := m.deliverDue(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("observe alert deliveries", "err", err)
		}
		if time.Since(cleaned) > time.Hour {
			if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM observe.alert_deliveries WHERE created_at < $1 AND status <> 'pending'`,
				time.Now().Add(-deliverKeep)); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("observe alert history cleanup", "err", err)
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

func (m *Module) deliverDue(ctx context.Context) error {
	for {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE observe.alert_deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT x.id, r.targets FROM observe.alert_deliveries x LEFT JOIN observe.alert_rules r ON r.id = x.rule_id
				WHERE x.status = 'pending' AND x.next_attempt_at <= now() ORDER BY x.next_attempt_at LIMIT $2 FOR UPDATE OF x SKIP LOCKED) c
			WHERE d.id = c.id RETURNING d.id::text, d.target_id, d.payload, d.attempts, COALESCE(c.targets, '[]')`, deliverLease, deliverBatch)
		type job struct {
			id, target string
			payload    AlertPayload
			attempts   int
			targets    []alertTarget
		}
		var jobs []job
		for rows.Next() {
			var j job
			if err := rows.Scan(&j.id, &j.target, &j.payload, &j.attempts, &j.targets); err != nil {
				rows.Close()
				return fmt.Errorf("scan delivery: %w", err)
			}
			jobs = append(jobs, j)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("claim deliveries: %w", err)
		}
		done := make(chan struct{}, len(jobs))
		for _, j := range jobs {
			go func() {
				defer func() { done <- struct{}{} }()
				err := fmt.Errorf("%w: the target was removed from the rule", errPermanent)
				for _, t := range j.targets {
					if t.ID == j.target {
						err = m.send(ctx, t, j.payload)
					}
				}
				m.finish(ctx, j.id, j.attempts, err)
			}()
		}
		for range jobs {
			<-done
		}
		if len(jobs) < deliverBatch || ctx.Err() != nil {
			return nil
		}
	}
}

func (m *Module) finish(ctx context.Context, id string, attempts int, err error) {
	ctx = context.WithoutCancel(ctx)
	var dbErr error
	switch {
	case err == nil:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE observe.alert_deliveries SET status = 'sent', sent_at = now(), last_error = '' WHERE id = $1`, id)
	case attempts >= deliverMax || errors.Is(err, errPermanent):
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE observe.alert_deliveries SET status = 'failed', last_error = $2 WHERE id = $1`, id, errText(err))
	default:
		// 30s, 2m, 8m, 32m
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE observe.alert_deliveries SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, 30*time.Second<<(2*(attempts-1)), errText(err))
	}
	if dbErr != nil {
		m.deps.Log.Error("record delivery", "delivery", id, "err", dbErr)
	}
}

func errText(err error) string {
	return cut(strings.TrimPrefix(err.Error(), errPermanent.Error()+": "), 300)
}
