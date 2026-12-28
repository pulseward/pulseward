// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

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

// recordTimeout bounds queueing a delivery and writing its outcome, which go on during a shutdown.
var recordTimeout = 5 * time.Second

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
	if ch.Type == "email" {
		return m.sendEmail(ctx, deliveryID, sec.Recipients, msg)
	}
	if ch.Type == "push" {
		return m.sendPush(ctx, deliveryID, sec.Members, msg)
	}
	rq, err := build(ch.Type, sec, msg, deliveryID)
	if err != nil {
		return fmt.Errorf("%w: %w", errPermanent, err)
	}
	body := rq.body
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rq.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: invalid channel URL", errPermanent)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Pulseward-Notify/1")
	for k, v := range rq.header {
		req.Header.Set(k, v)
	}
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
		if sec.Secret != "" && strings.Contains(err.Error(), sec.Secret) {
			// Defense in depth: the URL (where a Telegram token sits) was unwrapped above.
			return errors.New(strings.ReplaceAll(err.Error(), sec.Secret, "[token]"))
		}
		return err
	}
	if ch.Type == "telegram" && res.StatusCode/100 != 2 {
		// Telegram's JSON error (description, retry_after) picks a fixed hint; it is never kept.
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		_ = res.Body.Close()
		return telegramError(res.StatusCode, b)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	hint, permanent := statusHint(ch.Type, res.StatusCode)
	switch {
	case res.StatusCode/100 == 2:
		return nil
	case permanent:
		return fmt.Errorf("%w: HTTP %d%s", errPermanent, res.StatusCode, hint)
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound ||
		res.StatusCode == http.StatusGone:
		// Revoked webhooks and wrong keys do not heal by retrying.
		return fmt.Errorf("%w: HTTP %d", errPermanent, res.StatusCode)
	}
	return fmt.Errorf("HTTP %d", res.StatusCode)
}

// partialError: some recipients of an email or push channel accepted the message and others did not.
// retry: some failures were temporary. The delivery counts as sent once nothing is left to retry.
type partialError struct {
	msg   string
	retry bool
}

func (e *partialError) Error() string { return e.msg }

// retryLater: a temporary failure whose receiver named the wait before the next attempt (Telegram's
// retry_after); the backoff applies when it is shorter, an hour at most.
type retryLater struct {
	msg   string
	after time.Duration
}

func (e *retryLater) Error() string { return e.msg }

// sendEmail delivers msg over SMTP right away (core/mail SendEach), one message per recipient, so
// recipients never see each other and one bad address does not fail the rest. Mail errors carry no
// addresses.
func (m *Module) sendEmail(ctx context.Context, deliveryID string, to []string, msg *message) error {
	if !m.mailEnabled() {
		return fmt.Errorf("%w: email is not configured on this instance (PULSEWARD_SMTP_HOST)", errPermanent)
	}
	return m.sendEach(ctx, deliveryID, to, func(pending []string) []error {
		return m.mail.SendEach(ctx, formatEmail(msg, pending))
	})
}

// sendPush delivers msg to the devices of the members (user IDs) with push turned on.
func (m *Module) sendPush(ctx context.Context, deliveryID string, members []string, msg *message) error {
	if m.push == nil {
		return fmt.Errorf("%w: push notifications are not available", errPermanent)
	}
	n := msg.Notification
	n.Title = headline(msg)
	return m.sendEach(ctx, deliveryID, members, func(pending []string) []error {
		errs := make([]error, len(pending))
		var wg sync.WaitGroup
		for i, id := range pending {
			wg.Go(func() { errs[i] = m.push.PushAlert(ctx, id, msg.Org, n) })
		}
		wg.Wait()
		return errs
	})
}

// sendEach sends a delivery to each recipient (send returns one error per pending one). Recipients
// that accepted are remembered (email_done, keyed hashes) and skipped on retries. Outcome: nil when
// all accepted; partialError when some did (retried while a failure is temporary); otherwise the
// failure, permanent only when every failure is.
func (m *Module) sendEach(ctx context.Context, deliveryID string, to []string, send func(pending []string) []error) error {
	var done []string
	if err := m.deps.Pool.QueryRow(ctx, `SELECT email_done FROM notify.deliveries WHERE id = $1`, deliveryID).Scan(&done); err != nil {
		return fmt.Errorf("load delivery: %w", err)
	}
	var pending []string
	for _, a := range to {
		if !slices.Contains(done, m.recipientKey(a)) {
			pending = append(pending, a)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	var accepted []string
	var first error
	failed, temporary := 0, false
	for i, err := range send(pending) {
		if err == nil {
			accepted = append(accepted, m.recipientKey(pending[i]))
			continue
		}
		failed++
		if first == nil {
			first = err
		}
		var p interface{ Permanent() bool }
		if !errors.As(err, &p) || !p.Permanent() {
			temporary = true
		}
	}
	if len(accepted) > 0 {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if _, err := m.deps.Pool.Exec(wctx, `UPDATE notify.deliveries SET email_done = email_done || $2 WHERE id = $1`,
			deliveryID, accepted); err != nil {
			return fmt.Errorf("record recipients: %w", err)
		}
	}
	if failed == 0 {
		return nil
	}
	text := first.Error()
	if len(to) > 1 {
		text = fmt.Sprintf("%d of %d recipients failed: %s", failed, len(to), text)
	}
	switch {
	case len(done)+len(accepted) > 0:
		return &partialError{msg: text, retry: temporary}
	case temporary:
		return errors.New(text)
	}
	return fmt.Errorf("%w: %s", errPermanent, text)
}

// recipientKey is what email_done stores of an address (or a Push member's ID): an HMAC under the
// channel key, not the address itself.
func (m *Module) recipientKey(addr string) string {
	h := hmac.New(sha256.New, m.key)
	h.Write([]byte("recipient:" + strings.ToLower(addr)))
	return hex.EncodeToString(h.Sum(nil)[:16])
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

type job struct {
	id, org  string
	ch       channel
	msg      message
	attempts int
}

// claim takes up to n due deliveries (lease: the claim pushes next_attempt_at out, so a crashed
// worker's rows come back). The organization with the fewest running deliveries comes first, so one
// whose endpoints hang delays only itself. Deliveries about the same thing (DedupKey) to a channel go
// out in order: a recovery waits for the retries of its alert.
func (m *Module) claim(ctx context.Context, n int, running map[string]int) ([]job, error) {
	orgs := slices.Collect(maps.Keys(running))
	counts := make([]int, len(orgs))
	for i, org := range orgs {
		counts[i] = running[org]
	}
	rows, _ := m.deps.Pool.Query(ctx, `WITH pending AS (
			SELECT x.id, x.org_id, x.next_attempt_at, row_number() OVER (
				PARTITION BY x.channel_id, coalesce(nullif(x.payload->>'DedupKey', ''), x.id::text) ORDER BY x.created_at, x.id) AS pos
			FROM notify.deliveries x JOIN notify.channels c ON c.id = x.channel_id WHERE c.enabled AND x.status = 'pending'),
		due AS (
			SELECT p.id, p.next_attempt_at, coalesce(b.n, 0) + row_number() OVER (PARTITION BY p.org_id ORDER BY p.next_attempt_at) AS turn
			FROM pending p LEFT JOIN unnest($3::uuid[], $4::int[]) AS b(org, n) ON b.org = p.org_id WHERE p.pos = 1 AND p.next_attempt_at <= now())
		UPDATE notify.deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT x.id, c.type, c.secret FROM notify.deliveries x JOIN notify.channels c ON c.id = x.channel_id
				WHERE x.id IN (SELECT id FROM due ORDER BY turn, next_attempt_at LIMIT $2) AND x.status = 'pending' AND x.next_attempt_at <= now()
				FOR UPDATE OF x SKIP LOCKED) c
			WHERE d.id = c.id RETURNING d.id::text, d.org_id::text, d.channel_id::text, c.type, c.secret, d.payload, d.attempts`, lease, n, orgs, counts)
	jobs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (job, error) {
		var j job
		err := row.Scan(&j.id, &j.org, &j.ch.ID, &j.ch.Type, &j.ch.Sealed, &j.msg, &j.attempts)
		return j, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim deliveries: %w", err)
	}
	return jobs, nil
}

// deliverDue sends what is due, at most batchSize at once, and returns when nothing is left.
func (m *Module) deliverDue(ctx context.Context) error {
	running := map[string]int{} // per org
	done := make(chan string, batchSize)
	busy := 0
	var failed error
	for {
		// Not for every single free slot: a claim looks at all pending deliveries.
		if failed == nil && ctx.Err() == nil && batchSize-busy >= batchSize/4 {
			jobs, err := m.claim(ctx, batchSize-busy, running)
			failed = err
			for _, j := range jobs {
				busy++
				running[j.org]++
				go func() {
					defer func() { done <- j.org }()
					m.finish(ctx, j.id, j.attempts, m.send(ctx, j.ch, &j.msg, j.id))
				}()
			}
		}
		if busy == 0 {
			return failed
		}
		select {
		case org := <-done:
			busy--
			running[org]--
		case <-time.After(pollEvery): // what became due meanwhile
		}
	}
}

// finish records the outcome of attempt number attempts.
func (m *Module) finish(ctx context.Context, id string, attempts int, err error) {
	stopping := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	var dbErr error
	var partial *partialError
	switch {
	case err == nil:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'sent', sent_at = now(), last_error = '' WHERE id = $1`, id)
	case stopping && !errors.Is(err, errPermanent) && (!errors.As(err, &partial) || partial.retry):
		// Cut off by the shutdown: again after the start, no failed attempt.
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET attempts = attempts - 1, next_attempt_at = now() WHERE id = $1`, id)
	case errors.As(err, &partial) && (!partial.retry || attempts >= maxAttempts):
		// Some recipients got it: sent, with the failures noted.
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'sent', sent_at = now(), last_error = $2 WHERE id = $1`, id, errText(err))
	case attempts >= maxAttempts || errors.Is(err, errPermanent):
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET status = 'failed', last_error = $2 WHERE id = $1`, id, errText(err))
	default:
		wait := backoff(attempts)
		var later *retryLater
		if errors.As(err, &later) {
			wait = max(wait, min(later.after, time.Hour))
		}
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE notify.deliveries SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, wait, errText(err))
	}
	if dbErr != nil {
		m.deps.Log.Error("record delivery", "delivery", id, "err", dbErr)
	}
}

func errText(err error) string {
	return cut(strings.TrimPrefix(err.Error(), errPermanent.Error()+": "), 300)
}
