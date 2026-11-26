package auth

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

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
	return m.byIP.Allow(action+":"+ipKey(kernel.MetaFrom(r.Context()).IP), lim.n, lim.window)
}

// allowAccount applies lim to an email or user key.
func (m *Module) allowAccount(key string, lim limit) bool {
	return m.byAccount.Allow(key, lim.n, lim.window)
}
