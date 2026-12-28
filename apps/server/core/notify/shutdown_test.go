// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A send cut off by a shutdown costs no attempt, not even the last one, and goes out after the restart.
func TestShutdownKeepsAttempt(t *testing.T) {
	e := setup(t)
	o := e.org()
	hook := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in/x"})
	if err := e.m.Notify(context.Background(), o.Org, []string{hook.ID}, sample.Notification); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE notify.deliveries SET attempts = $2 WHERE channel_id = $1`, hook.ID, maxAttempts-1); err != nil {
		t.Fatal(err)
	}
	client := e.m.client
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.m.client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	_ = e.m.deliverDue(ctx)
	if s, _, a, w := e.state(hook.ID); s != "pending" || a != maxAttempts-1 || w > 0 {
		t.Fatalf("after the shutdown: %s, %d attempts, due in %v", s, a, w)
	}
	e.m.client = client
	if err := e.m.deliverDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s, _, a, _ := e.state(hook.ID); s != "sent" || a != maxAttempts || e.rc.count() != 1 {
		t.Fatalf("after the restart: %s, %d attempts, %d requests", s, a, e.rc.count())
	}

	// What a retry cannot fix stays final, also during a shutdown.
	if err := e.m.Notify(context.Background(), o.Org, []string{hook.ID}, sample.Notification); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := e.pool.QueryRow(context.Background(), `SELECT id::text FROM notify.deliveries WHERE channel_id = $1 AND status = 'pending'`, hook.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.m.finish(ctx, id, 1, errPermanent)
	if s, _, _, _ := e.state(hook.ID); s != "failed" {
		t.Fatalf("permanent failure during a shutdown: %s", s)
	}
}

// A locked row does not hold up the shutdown: recording an outcome gives up after recordTimeout.
func TestRecordTimeout(t *testing.T) {
	e := setup(t)
	prev := recordTimeout
	recordTimeout = 200 * time.Millisecond
	t.Cleanup(func() { recordTimeout = prev })
	o := e.org()
	hook := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in/x"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := e.m.Notify(ctx, o.Org, []string{hook.ID}, sample.Notification); err != nil {
		t.Fatal(err)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var id string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM notify.deliveries WHERE channel_id = $1 FOR UPDATE`, hook.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		e.m.finish(ctx, id, 1, nil)
		done <- e.m.sendEach(ctx, id, []string{"a@b.example"}, func([]string) []error { return []error{nil} })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("recording recipients: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the row lock")
	}
}

// Notify is called after the caller's commit: a shutdown right then must not lose the notification.
func TestNotifyDuringShutdown(t *testing.T) {
	e := setup(t)
	o := e.org()
	hook := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in/x"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.m.Notify(ctx, o.Org, []string{hook.ID}, sample.Notification); err != nil {
		t.Fatal(err)
	}
	if s, _, _, _ := e.state(hook.ID); s != "pending" {
		t.Fatalf("delivery is %s, want pending", s)
	}
}
