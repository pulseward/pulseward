package auth

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// limiter is an in-memory sliding-window rate limiter keyed by e.g. "login:ip:1.2.3.4".
// ponytail: per process, capped at maxKeys keys, eviction is an O(n) scan when full. Move to
// Postgres-backed counters once Pulseward runs more than one instance.
type limiter struct {
	mu      sync.Mutex
	keys    map[string]*window
	maxKeys int
	now     func() time.Time
}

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

func newLimiter() *limiter {
	return &limiter{keys: map[string]*window{}, maxKeys: 100_000, now: time.Now}
}

// allow records a hit for key and reports whether it is within n hits per window.
func (l *limiter) allow(key string, n int, size time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w, ok := l.keys[key]
	if !ok {
		if len(l.keys) >= l.maxKeys && !l.evict(now) {
			return false // every tracked key is blocked: never forget one to admit a newcomer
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

// evict frees room: drops every fully expired key, else the least recently used key that is
// not over its limit. Blocked keys are never evicted, so flooding with new keys cannot unblock anyone.
func (l *limiter) evict(now time.Time) bool {
	var lru string
	var lruAt time.Time
	for k, w := range l.keys {
		blocked := w.prune(now)
		if len(w.hits) == 0 {
			delete(l.keys, k)
			continue
		}
		if !blocked && (lru == "" || w.hits[len(w.hits)-1].Before(lruAt)) {
			lru, lruAt = k, w.hits[len(w.hits)-1]
		}
	}
	if len(l.keys) < l.maxKeys {
		return true
	}
	if lru == "" {
		return false
	}
	delete(l.keys, lru)
	return true
}

// ipKey is the rate-limit bucket of a client IP: IPv6 clients by their /64, since one host usually owns a whole /64.
func ipKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, _ := a.Prefix(64)
	return p.String()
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

// allowIP applies lim to the request's client IP bucket for action.
func (m *Module) allowIP(r *http.Request, action string, lim limit) bool {
	return m.allow(action+":ip:"+ipKey(kernel.MetaFrom(r.Context()).IP), lim)
}
