// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"testing"
	"time"
)

func TestAllow(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := New(10) // burst 100
	if ok, _ := l.Allow("p", 100, now); !ok {
		t.Fatal("burst")
	}
	if ok, wait := l.Allow("p", 20, now); ok || wait != 2*time.Second {
		t.Fatalf("empty: %v %v", ok, wait)
	}
	if ok, _ := l.Allow("other", 50, now); !ok {
		t.Fatal("keys share a bucket")
	}
	if ok, _ := l.Allow("p", 20, now.Add(2*time.Second)); !ok {
		t.Fatal("refill")
	}
	if ok, _ := l.Allow("q", 1000, now); !ok { // larger than the burst: admitted on a full bucket
		t.Fatal("oversized request starves")
	}
}

func TestRetryAfter(t *testing.T) {
	for wait, want := range map[time.Duration]string{0: "1", 20 * time.Millisecond: "1", time.Second: "1", 1001 * time.Millisecond: "2"} {
		if got := RetryAfter(wait); got != want {
			t.Errorf("%v: %s, want %s", wait, got, want)
		}
	}
}
