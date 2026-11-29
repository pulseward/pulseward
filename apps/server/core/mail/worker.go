// SPDX-License-Identifier: AGPL-3.0-only

package mail

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	pollEvery   = 5 * time.Second
	maxAttempts = 5
	// lease: a claimed message is retried after this if the worker dies. Messages are claimed one at
	// a time, so it only needs to outlast one SMTP conversation (dialTimeout+sessionTimeout): a slow
	// send never outlives its claim and another instance never sends the message twice.
	lease   = 3 * time.Minute
	history = 7 * 24 * time.Hour
	// reloadEvery: settings saved on another instance apply here within this.
	reloadEvery = 30 * time.Second
)

// backoff is the wait after failed attempt n (1-based): 1m, 4m, 16m, 64m.
func backoff(n int) time.Duration { return time.Minute << (2 * (n - 1)) }

func (m *Module) runWorker(ctx context.Context) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	var cleaned, loaded time.Time
	for {
		// Another instance may have saved new settings on the admin page.
		if !m.env && time.Since(loaded) > reloadEvery {
			if err := m.Reload(ctx); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("load mail settings", "err", err)
			}
			loaded = time.Now()
		}
		if m.Enabled() {
			if err := m.deliverDue(ctx); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("deliver mail", "err", err)
			}
		}
		if time.Since(cleaned) > time.Hour {
			if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM mail.outbox WHERE created_at < $1 AND status <> 'pending'`,
				time.Now().Add(-history)); err != nil && ctx.Err() == nil {
				m.deps.Log.Error("mail history cleanup", "err", err)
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

// deliverDue claims due messages one at a time (the claim pushes next_attempt_at out by the lease,
// so a crashed instance's rows come back; SKIP LOCKED keeps instances apart) and sends each.
// ponytail: sequential within an instance; mail volume is low (resets, invitations, alerts).
func (m *Module) deliverDue(ctx context.Context) error {
	for ctx.Err() == nil {
		var id, tag string
		var payload []byte
		var attempts int
		err := m.deps.Pool.QueryRow(ctx, `UPDATE mail.outbox o SET attempts = o.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT id FROM mail.outbox WHERE status = 'pending' AND next_attempt_at <= now()
				ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED) due
			WHERE o.id = due.id RETURNING o.id::text, o.tag, o.payload, o.attempts`, lease).Scan(&id, &tag, &payload, &attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		msg, err := m.open(payload)
		c := m.cfg()
		switch {
		case err != nil:
			err = &sendError{msg: "cannot decrypt the message (was PULSEWARD_SECRET_KEY changed?)", permanent: true}
		case c.Host == "": // switched off on the admin page meanwhile
			err = &sendError{msg: "email was switched off", permanent: true}
		default:
			err = deliver(ctx, c, []outgoing{{msg.To, build(c.From, msg, time.Now())}})[0]
		}
		m.finish(ctx, id, tag, attempts, err)
	}
	return nil
}

// finish records attempt number attempts; a sent or failed message loses its body.
func (m *Module) finish(ctx context.Context, id, tag string, attempts int, err error) {
	ctx = context.WithoutCancel(ctx)
	var se *sendError
	permanent := errors.As(err, &se) && se.permanent
	var dbErr error
	switch {
	case err == nil:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE mail.outbox SET status = 'sent', sent_at = now(), payload = NULL, last_error = '' WHERE id = $1`, id)
	case attempts >= maxAttempts || permanent:
		m.deps.Log.Error("mail failed", "mail_id", id, "tag", tag, "attempts", attempts, "err", err, "detail", detailOf(err))
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE mail.outbox SET status = 'failed', payload = NULL, last_error = $2 WHERE id = $1`, id, cut(err.Error(), 300))
	default:
		m.deps.Log.Warn("mail delivery retried", "mail_id", id, "tag", tag, "attempts", attempts, "err", err, "detail", detailOf(err))
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE mail.outbox SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, backoff(attempts), cut(err.Error(), 300))
	}
	if dbErr != nil {
		m.deps.Log.Error("record mail delivery", "mail_id", id, "err", dbErr)
	}
}

func detailOf(err error) string {
	var se *sendError
	if errors.As(err, &se) {
		return se.detail
	}
	return ""
}
