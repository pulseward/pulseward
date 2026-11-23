package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
)

const (
	pollEvery   = 2 * time.Second
	batchSize   = 20
	maxAttempts = 5
	lease       = 2 * time.Minute // a claimed delivery is retried after this if the worker dies
	history     = 7 * 24 * time.Hour
)

// backoff is the wait after failed attempt n (1-based): 30s, 2m, 8m, 32m.
func backoff(n int) time.Duration { return 30 * time.Second << (2 * (n - 1)) }

// errPermanent marks failures a retry cannot fix.
var errPermanent = errors.New("permanent")

// channel is what sending needs of a channel row.
type channel struct {
	ID, Type, Sealed string
}

// send posts m to ch. Errors never contain the URL (it may embed a secret) and response bodies are
// not read into anything (an error page may echo the request path).
func (m *Module) send(ctx context.Context, ch channel, msg *message, deliveryID string) error {
	sec, err := m.open(ch.Sealed)
	if err != nil {
		return fmt.Errorf("%w: cannot decrypt the channel settings (was PULSEWARD_SECRET_KEY changed?)", errPermanent)
	}
	body, err := format(ch.Type, msg, deliveryID)
	if err != nil {
		return fmt.Errorf("%w: %v", errPermanent, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sec.URL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: invalid channel URL", errPermanent)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Pulseward-Notify/1")
	if ch.Type == "webhook" || ch.Type == "alphorn" {
		req.Header.Set("X-Pulseward-Event", msg.Event)
		req.Header.Set("X-Pulseward-Delivery", deliveryID)
	}
	if sec.Secret != "" {
		switch ch.Type {
		case "webhook":
			req.Header.Set("X-Pulseward-Signature", signature(sec.Secret, time.Now(), body))
		case "alphorn":
			req.Header.Set("Authorization", "Bearer "+sec.Secret)
		}
	}
	res, err := m.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error.Error() includes the URL
		}
		switch {
		case errors.Is(err, safehttp.ErrBlocked):
			return fmt.Errorf("%w: the URL resolves to a private or local address", errPermanent)
		case ue != nil && ue.Timeout():
			return errors.New("timed out")
		}
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	switch {
	case res.StatusCode/100 == 2:
		return nil
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound ||
		res.StatusCode == http.StatusGone:
		// Revoked webhooks and wrong keys do not heal by retrying.
		return fmt.Errorf("%w: HTTP %d", errPermanent, res.StatusCode)
	}
	return fmt.Errorf("HTTP %d", res.StatusCode)
}

func (m *Module) runWorker(ctx context.Context) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	var cleaned time.Time
	for {
		if err := m.deliverDue(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("deliver notifications", "err", err)
		}
		if time.Since(cleaned) > time.Hour {
			if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM notify.deliveries WHERE created_at < $1 AND status <> 'pending'`,
				time.Now().Add(-history)); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("notification history cleanup", "err", err)
			}
			cleaned = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.wake:
		}
	}
}

// deliverDue claims due deliveries in batches (lease: the claim pushes next_attempt_at out, so a
// crashed worker's rows come back) and sends each batch concurrently.
func (m *Module) deliverDue(ctx context.Context) error {
	for {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE notify.deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT x.id, c.type, c.secret FROM notify.deliveries x JOIN notify.channels c ON c.id = x.channel_id
				WHERE x.status = 'pending' AND x.next_attempt_at <= now() ORDER BY x.next_attempt_at LIMIT $2 FOR UPDATE OF x SKIP LOCKED) c
			WHERE d.id = c.id RETURNING d.id::text, d.channel_id::text, c.type, c.secret, d.payload, d.attempts`, lease, batchSize)
		type job struct {
			id       string
			ch       channel
			msg      message
			attempts int
		}
		var jobs []job
		for rows.Next() {
			var j job
			if err := rows.Scan(&j.id, &j.ch.ID, &j.ch.Type, &j.ch.Sealed, &j.msg, &j.attempts); err != nil {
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
				m.finish(ctx, j.id, j.attempts, m.send(ctx, j.ch, &j.msg, j.id))
			}()
		}
		for range jobs {
			<-done
		}
		if len(jobs) < batchSize || ctx.Err() != nil {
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
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'sent', sent_at = now(), last_error = '' WHERE id = $1`, id)
	case attempts >= maxAttempts || errors.Is(err, errPermanent):
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'failed', last_error = $2 WHERE id = $1`, id, errText(err))
	default:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, backoff(attempts), errText(err))
	}
	if dbErr != nil {
		m.deps.Log.Error("record delivery", "delivery", id, "err", dbErr)
	}
}

func errText(err error) string {
	return cut(strings.TrimPrefix(err.Error(), errPermanent.Error()+": "), 300)
}
