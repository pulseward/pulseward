package auth

import (
	"net/http"
	"sync"
	"time"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// limiter is an in-memory sliding-window rate limiter keyed by e.g. "login:ip:1.2.3.4".
// ponytail: per process and capped at maxKeys keys; when full it sweeps expired windows and, if
// still full, starts over. Move to Postgres-backed counters once Pulseward runs more than one instance.
type limiter struct {
	mu      sync.Mutex
	hits    map[string][]time.Time
	maxKeys int
	now     func() time.Time
}

func newLimiter() *limiter {
	return &limiter{hits: map[string][]time.Time{}, maxKeys: 100_000, now: time.Now}
}

// allow records a hit for key and reports whether it is within n hits per window.
func (l *limiter) allow(key string, n int, window time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cut := now.Add(-window)
	ts := l.hits[key]
	i := 0
	for i < len(ts) && !ts[i].After(cut) {
		i++
	}
	ts = ts[i:]
	if len(ts) >= n {
		l.hits[key] = ts
		return false
	}
	if _, ok := l.hits[key]; !ok && len(l.hits) >= l.maxKeys {
		l.sweep(now)
	}
	l.hits[key] = append(ts, now)
	return true
}

// sweep drops keys whose newest hit is older than the longest window in use.
func (l *limiter) sweep(now time.Time) {
	for k, ts := range l.hits {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > time.Hour {
			delete(l.hits, k)
		}
	}
	if len(l.hits) >= l.maxKeys {
		clear(l.hits)
	}
}

var errRateLimited = kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again later.")

type limit struct {
	n      int
	window time.Duration
}

var (
	limitPerIP    = limit{20, time.Minute}
	limitPerEmail = limit{10, 15 * time.Minute}
	limitSignup   = limit{10, time.Hour} // setup and register, per IP
)

func (m *Module) allow(key string, lim limit) bool { return m.limits.allow(key, lim.n, lim.window) }
