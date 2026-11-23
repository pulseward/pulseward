package auth

import (
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// limiter is an in-memory sliding-window rate limiter for one key class (IPs or accounts), so
// classes never compete for the same table. Lookups are O(1); expired keys are swept at most
// every sweepEvery, or when the table is full.
// ponytail: per process and capped at maxKeys keys of memory; move the counters to Postgres once
// Pulseward runs more than one instance.
type limiter struct {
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

func newLimiter() *limiter {
	return &limiter{keys: map[string]*window{}, maxKeys: 100_000, now: time.Now}
}

// allow records a hit for key and reports whether it is within n hits per window.
func (l *limiter) allow(key string, n int, size time.Duration) bool {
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

// blocked reports whether key is over its limit, without recording a hit (allow records one).
func (l *limiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.keys[key]
	return ok && w.prune(l.now())
}

func (l *limiter) sweep(now time.Time) {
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
func (l *limiter) evict(now time.Time) {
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
	// Failed password sign-ins of one account from all sources (per source: limitPerEmail).
	limitLoginAccount = limit{100, 15 * time.Minute}
)

// allowIP applies lim to the request's client IP bucket for action. Call it before allowAccount,
// so one source cannot mint account buckets freely.
func (m *Module) allowIP(r *http.Request, action string, lim limit) bool {
	return m.byIP.allow(action+":"+ipKey(kernel.MetaFrom(r.Context()).IP), lim.n, lim.window)
}

// allowAccount applies lim to an email or user key.
func (m *Module) allowAccount(key string, lim limit) bool {
	return m.byAccount.allow(key, lim.n, lim.window)
}
