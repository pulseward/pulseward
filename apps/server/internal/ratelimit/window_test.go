// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := NewWindow()
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	for i := range 3 {
		if !l.Allow("k", 3, time.Minute) {
			t.Fatalf("hit %d rejected", i)
		}
	}
	if l.Allow("k", 3, time.Minute) {
		t.Fatal("4th hit allowed")
	}
	now = now.Add(61 * time.Second)
	if !l.Allow("k", 3, time.Minute) {
		t.Fatal("window did not slide")
	}
}

func TestLimiterFloodKeepsBlockedKeys(t *testing.T) {
	l := NewWindow()
	l.maxKeys = 10
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	l.Allow("attacker", 1, time.Hour)
	if l.Allow("attacker", 1, time.Hour) {
		t.Fatal("not blocked")
	}
	for i := range 100 { // spray unique keys
		now = now.Add(time.Millisecond)
		if !l.Allow(fmt.Sprintf("spray-%d", i), 5, time.Hour) {
			t.Fatalf("newcomer %d refused", i)
		}
	}
	if len(l.keys) > 10 {
		t.Fatalf("limiter grew past its cap: %d keys", len(l.keys))
	}
	if l.Allow("attacker", 1, time.Hour) {
		t.Fatal("flooding unblocked a blocked key")
	}
}

func TestLimiterFullOfBlockedKeysAdmitsNewcomer(t *testing.T) {
	l := NewWindow()
	l.maxKeys = 2
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	l.Allow("a", 1, time.Hour)
	now = now.Add(time.Second)
	l.Allow("b", 1, time.Hour)
	if !l.Allow("c", 1, time.Hour) {
		t.Fatal("newcomer refused because the table is full")
	}
	if _, ok := l.keys["b"]; !ok {
		t.Fatal("evicted the later block instead of the one ending soonest")
	}
}

func TestLimiterReclaimsExpiredKeys(t *testing.T) {
	l := NewWindow()
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	for i := range 50 {
		l.Allow(fmt.Sprintf("k%d", i), 3, time.Minute)
	}
	now = now.Add(2 * time.Minute) // past sweepEvery and every window
	l.Allow("fresh", 3, time.Minute)
	if len(l.keys) != 1 {
		t.Fatalf("expired keys not reclaimed: %d keys", len(l.keys))
	}
}
