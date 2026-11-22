package errors

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
)

const (
	alertPoll        = 2 * time.Second
	alertBatch       = 20
	alertMaxAttempts = 5
	alertLease       = 2 * time.Minute // a claimed delivery is retried after this if the worker dies
	alertHistory     = 7 * 24 * time.Hour
)

var targetTypes = []string{"slack", "discord", "teams", "googlechat", "generic"}

// alertBackoff is the wait after failed attempt n (1-based): 30s, 2m, 8m, 32m.
func alertBackoff(n int) time.Duration { return 30 * time.Second << (2 * (n - 1)) }

var triggerLabel = map[string]string{
	"issue.new": "New issue", "issue.regression": "Regression", "issue.frequency": "Frequent issue", "test": "Test alert",
}

// formatAlert renders p as the request body for a target type.
func formatAlert(typ string, p alertPayload) ([]byte, error) {
	i := p.Issue
	head := triggerLabel[p.Event] + " in " + p.Project
	if p.Rule != "" {
		head += " (" + p.Rule + ")"
	}
	title := i.ShortID + ": " + i.Title
	facts := [][2]string{{"Level", i.Level}, {"Environment", p.Environment}, {"Events", strconv.FormatInt(i.EventCount, 10)}}
	var v any
	switch typ {
	case "generic":
		v = p
	case "slack":
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
		link := "*" + esc(title) + "*"
		if i.URL != "" {
			link = "*<" + i.URL + "|" + esc(title) + ">*"
		}
		var ctx []string
		for _, f := range facts {
			if f[1] != "" {
				ctx = append(ctx, f[0]+": "+esc(f[1]))
			}
		}
		text := link
		if i.Culprit != "" {
			text += "\n" + esc(i.Culprit)
		}
		v = map[string]any{
			"text": esc(head + ": " + title),
			"blocks": []any{
				map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": esc(head)}},
				map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": cut(text, 3000)}},
				map[string]any{"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": strings.Join(ctx, " · ")}}},
			},
		}
	case "discord":
		var fields []any
		for _, f := range facts {
			if f[1] != "" {
				fields = append(fields, map[string]any{"name": f[0], "value": f[1], "inline": true})
			}
		}
		embed := map[string]any{"title": cut(title, 256), "description": cut(i.Culprit, 4096), "color": levelColor(i.Level),
			"fields": fields, "footer": map[string]any{"text": cut(head, 2048)}}
		if i.URL != "" {
			embed["url"] = i.URL
		}
		if !i.LastSeen.IsZero() {
			embed["timestamp"] = i.LastSeen.UTC().Format(time.RFC3339)
		}
		v = map[string]any{"content": cut(head, 2000), "embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
	case "teams":
		// An Adaptive Card in a message, the format of Teams Workflows ("Post to a channel when a
		// webhook request is received"); the retired Office 365 connectors took MessageCards.
		// TextBlocks render markdown: escape it so event text cannot add links or formatting.
		md := strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "*", `\*`, "_", `\_`,
			"`", "\\`", "#", `\#`, "<", "&lt;", ">", "&gt;").Replace
		var fs []any
		for _, f := range facts {
			if f[1] != "" {
				fs = append(fs, map[string]any{"title": f[0], "value": md(f[1])})
			}
		}
		card := map[string]any{
			"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4",
			"body": []any{
				map[string]any{"type": "TextBlock", "text": md(head), "isSubtle": true, "wrap": true},
				map[string]any{"type": "TextBlock", "text": md(title), "weight": "Bolder", "size": "Medium", "wrap": true},
				map[string]any{"type": "TextBlock", "text": md(i.Culprit), "wrap": true},
				map[string]any{"type": "FactSet", "facts": fs},
			},
		}
		if i.URL != "" {
			card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open issue", "url": i.URL}}
		}
		v = map[string]any{"type": "message", "attachments": []any{
			map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card},
		}}
	case "googlechat":
		// Google Chat incoming webhook: text with *bold* and <url|label> links; escape <, > and & so
		// event text cannot add links or mentions (<users/all>).
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
		text := "*" + esc(title) + "*"
		if i.URL != "" {
			text = "<" + i.URL + "|" + esc(title) + ">"
		}
		lines := []string{esc(head), text}
		if i.Culprit != "" {
			lines = append(lines, esc(i.Culprit))
		}
		var ctx []string
		for _, f := range facts {
			if f[1] != "" {
				ctx = append(ctx, f[0]+": "+esc(f[1]))
			}
		}
		v = map[string]any{"text": cut(strings.Join(append(lines, strings.Join(ctx, " · ")), "\n"), 4000)}
	default:
		return nil, fmt.Errorf("unknown target type %q", typ)
	}
	return json.Marshal(v)
}

func levelColor(level string) int {
	switch level {
	case "fatal", "error":
		return 0xE5484D
	case "warning":
		return 0xF5A623
	}
	return 0x8B8D98
}

// errPermanent marks failures a retry cannot fix.
var errPermanent = stderrors.New("permanent")

// send posts p to a target. Errors never contain the URL (it may embed a secret).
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
		if stderrors.As(err, &ue) {
			err = ue.Err // url.Error.Error() includes the URL
		}
		switch {
		case stderrors.Is(err, safehttp.ErrBlocked):
			return fmt.Errorf("%w: the webhook resolves to a private or local address", errPermanent)
		case ue != nil && ue.Timeout():
			return stderrors.New("timed out")
		}
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	// The body is not kept: an error page may echo the request path, which can hold the secret.
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return nil
}

func (m *Module) runAlerts(ctx context.Context) {
	t := time.NewTicker(alertPoll)
	defer t.Stop()
	var cleaned time.Time
	for {
		if err := m.deliverDue(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("deliver alerts", "err", err)
		}
		if time.Since(cleaned) > time.Hour {
			if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM errors.alert_deliveries WHERE created_at < $1 AND status <> 'pending'`,
				time.Now().Add(-alertHistory)); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("alert history cleanup", "err", err)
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

// deliverDue claims due deliveries in batches (lease: the claim pushes next_attempt_at out, so a
// crashed worker's rows come back) and sends each batch concurrently.
func (m *Module) deliverDue(ctx context.Context) error {
	for {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE errors.alert_deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT x.id, r.targets FROM errors.alert_deliveries x LEFT JOIN errors.alert_rules r ON r.id = x.rule_id
				WHERE x.status = 'pending' AND x.next_attempt_at <= now() ORDER BY x.next_attempt_at LIMIT $2 FOR UPDATE OF x SKIP LOCKED) c
			WHERE d.id = c.id RETURNING d.id::text, d.target_id, d.payload, d.attempts, c.targets`, alertLease, alertBatch)
		type job struct {
			id, target string
			payload    alertPayload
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
		if len(jobs) < alertBatch || ctx.Err() != nil {
			return nil
		}
	}
}

// finish records the outcome of attempt number attempts.
func (m *Module) finish(ctx context.Context, id string, attempts int, err error) {
	ctx = context.WithoutCancel(ctx)
	var dbErr error
	switch {
	case err == nil:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE errors.alert_deliveries SET status = 'sent', sent_at = now(), last_error = '' WHERE id = $1`, id)
	case attempts >= alertMaxAttempts || stderrors.Is(err, errPermanent):
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE errors.alert_deliveries SET status = 'failed', last_error = $2 WHERE id = $1`, id, errText(err))
	default:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE errors.alert_deliveries SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, alertBackoff(attempts), errText(err))
	}
	if dbErr != nil {
		m.deps.Log.Error("record delivery", "delivery", id, "err", dbErr)
	}
}

func errText(err error) string {
	return cut(strings.TrimPrefix(err.Error(), errPermanent.Error()+": "), 300)
}
