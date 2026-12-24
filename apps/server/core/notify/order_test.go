// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// A recovery waits for the retry of its alert: the last message tells the state.
func TestDeliveryOrder(t *testing.T) {
	e := setup(t)
	o := e.org()
	ctx := context.Background()
	hook := e.create(o, map[string]any{"name": "PD", "type": "webhook", "url": "https://hooks.example.com/in/x", "secret": "whsec_0123456789abcdef"})
	send := func(event, key string) {
		if err := e.m.Notify(ctx, o.Org, []string{hook.ID}, kernel.Notification{Source: "uptime", Event: event, Title: event, DedupKey: key}); err != nil {
			t.Fatal(err)
		}
		if err := e.m.deliverDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	e.rc.codes = []int{503}
	send("down", "1")
	send("up", "1")
	send("other", "2")
	e.due()
	if err := e.m.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range e.rc.bodies {
		var w webhookBody
		_ = json.Unmarshal(b, &w)
		got = append(got, w.Event)
	}
	if s := strings.Join(got, " "); s != "down other down up" {
		t.Errorf("sent %q", s)
	}
}

// The queue of one organization does not hold back another's alert.
func TestDeliveryFairness(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	busy, other := e.org(), e.org()
	notify := func(o org) {
		ch := e.create(o, map[string]any{"name": "Hook", "type": "webhook", "url": "https://hooks.example.com/in/x"})
		n := 1
		if o.ID == busy.ID {
			n = 30
		}
		for range n {
			if err := e.m.Notify(ctx, o.Org, []string{ch.ID}, kernel.Notification{Source: "uptime", Event: "x", Title: "x"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	notify(busy)
	notify(other)
	jobs, err := e.m.claim(ctx, 5, map[string]int{busy.ID: 15})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, j := range jobs {
		if j.org == other.ID {
			n++
		}
	}
	if len(jobs) != 5 || n != 1 {
		t.Errorf("%d claimed, %d of the other organization", len(jobs), n)
	}
}
