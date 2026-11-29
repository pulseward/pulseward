// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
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

// loginBlocked says whether failed password sign-ins of the (account, source) pair (limitPerEmail)
// or of the account (limitLoginAccount) are used up. They live in Postgres (auth.login_failures),
// shared by every instance; the other limits stay in memory per instance.
func (m *Module) loginBlocked(ctx context.Context, pair, account string) (bool, error) {
	var blocked bool
	err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.login_failures WHERE
		(key = $1 AND failures >= $3 AND window_start > now() - make_interval(secs => $4)) OR
		(key = $2 AND failures >= $5 AND window_start > now() - make_interval(secs => $6)))`,
		hashCode(m.failKey, pair), hashCode(m.failKey, account),
		limitPerEmail.n, limitPerEmail.window.Seconds(), limitLoginAccount.n, limitLoginAccount.window.Seconds()).Scan(&blocked)
	return blocked, err
}

// loginFailed counts one failed password sign-in for the pair and the account; a bucket whose window
// is over starts a new one. Up to 100 rows older than a day are removed on the way (skipping rows
// another sign-in is pruning), so a failure's work stays bounded and spraying cannot grow the table.
func (m *Module) loginFailed(ctx context.Context, pair, account string) error {
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.login_failures WHERE key IN (SELECT key FROM auth.login_failures
		WHERE window_start < now() - interval '1 day' LIMIT 100 FOR UPDATE SKIP LOCKED)`); err != nil {
		return err
	}
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO auth.login_failures AS f (key, failures, window_start)
		VALUES ($1, 1, now()), ($2, 1, now())
		ON CONFLICT (key) DO UPDATE SET
			failures = CASE WHEN f.window_start > now() - make_interval(secs => CASE WHEN f.key = $1 THEN $3::float8 ELSE $4::float8 END) THEN f.failures + 1 ELSE 1 END,
			window_start = CASE WHEN f.window_start > now() - make_interval(secs => CASE WHEN f.key = $1 THEN $3::float8 ELSE $4::float8 END) THEN f.window_start ELSE now() END`,
		hashCode(m.failKey, pair), hashCode(m.failKey, account), limitPerEmail.window.Seconds(), limitLoginAccount.window.Seconds())
	return err
}
