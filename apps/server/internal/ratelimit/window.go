// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"slices"
	"sync"
	"time"
)

// Window is an in-memory sliding-window rate limiter for one key class (IPs, accounts, orgs), so
// classes never compete for the same table. Lookups are O(1); expired keys are swept at most
// every sweepEvery, or when the table is full.
// ponytail: per process and capped at maxKeys keys of memory; move the counters to Postgres once
// Pulseward runs more than one instance.
type Window struct {
	mu        sync.Mutex
	keys      map[string]*window
	maxKeys   int
	now       func() time.Time
	lastSweep time.Time
}

const sweepEvery = 30 * time.Second

type window struct {
	hits []time.Time // within the window, oldest first
	n    int
	size time.Duration
}

// prune drops hits outside the window and reports whether the key is over its limit.
func (w *window) prune(now time.Time) (blocked bool) {
	i := 0
	for i < len(w.hits) && !w.hits[i].After(now.Add(-w.size)) {
		i++
	}
	w.hits = w.hits[i:]
	return len(w.hits) >= w.n
}

// NewWindow returns an empty sliding-window limiter.
func NewWindow() *Window {
	return &Window{keys: map[string]*window{}, maxKeys: 100_000, now: time.Now}
}

// Allow records a hit for key and reports whether it is within n hits per window.
func (l *Window) Allow(key string, n int, size time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastSweep) > sweepEvery {
		l.sweep(now)
	}
	w, ok := l.keys[key]
	if !ok {
		if len(l.keys) >= l.maxKeys {
			l.sweep(now)
			if len(l.keys) >= l.maxKeys {
				l.evict(now)
			}
		}
		w = &window{n: n, size: size}
		l.keys[key] = w
	}
	if w.prune(now) {
		return false
	}
	w.hits = append(w.hits, now)
	return true
}

// Blocked reports whether key is over its limit, without recording a hit (Allow records one).
func (l *Window) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.keys[key]
	return ok && w.prune(l.now())
}

func (l *Window) sweep(now time.Time) {
	l.lastSweep = now
	for k, w := range l.keys {
		if w.prune(now); len(w.hits) == 0 {
			delete(l.keys, k)
		}
	}
}

// evict frees a tenth of the table (amortising the scan): least recently used unblocked keys
// first, then the blocked keys whose block ends soonest. A newcomer is never refused for lack of
// room, and a recent block survives a flood as long as unblocked keys can go instead.
func (l *Window) evict(now time.Time) {
	type cand struct {
		key     string
		blocked bool
		at      time.Time // last hit (unblocked) or block end (blocked)
	}
	cands := make([]cand, 0, len(l.keys))
	for k, w := range l.keys {
		if w.prune(now) {
			cands = append(cands, cand{k, true, w.hits[0].Add(w.size)})
		} else {
			cands = append(cands, cand{k, false, w.hits[len(w.hits)-1]})
		}
	}
	slices.SortFunc(cands, func(a, b cand) int {
		if a.blocked != b.blocked {
			if a.blocked {
				return 1
			}
			return -1
		}
		return a.at.Compare(b.at)
	})
	for _, c := range cands[:max(1, l.maxKeys/10)] {
		delete(l.keys, c.key)
	}
}
