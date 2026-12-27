// SPDX-License-Identifier: AGPL-3.0-only

// Package ratelimit is in-memory rate limiting: a token bucket per key (Limiter: a project, bursting
// up to 10x the rate) and a sliding window per key (Window: n hits per period, e.g. 50 per hour).
package ratelimit

import (
	"math"
	"strconv"
	"sync"
	"time"
)

// ponytail: in memory, per process: with N instances a key may use N x the rate. Move the
// buckets to Postgres (or sticky routing) when more than one instance serves ingestion.
const maxKeys = 10000 // tracked keys; the map is reset when full

type Limiter struct {
	mu      sync.Mutex
	rate    func() float64 // the burst (bucket size) is 10x the rate
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

// New returns a limiter refilling rate tokens per second.
func New(rate float64) *Limiter { return NewFunc(func() float64 { return rate }) }

// NewFunc is New with a rate that may change at runtime.
func NewFunc(rate func() float64) *Limiter {
	return &Limiter{rate: rate, buckets: map[string]*bucket{}}
}

// Allow takes n tokens for key. When short it returns false and the wait until n are there
// (a request larger than the burst is admitted on a full bucket, so it can never starve).
func (l *Limiter) Allow(key string, n int, now time.Time) (bool, time.Duration) {
	rate := l.rate()
	burst := rate * 10
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= maxKeys {
			clear(l.buckets) // ponytail: everyone gets a fresh burst; evict idle buckets if this is ever hit
		}
		b = &bucket{tokens: burst, at: now}
		l.buckets[key] = b
	}
	b.tokens = math.Min(burst, b.tokens+now.Sub(b.at).Seconds()*rate)
	b.at = now
	need := math.Min(float64(n), burst)
	if b.tokens < need {
		return false, time.Duration((need - b.tokens) / rate * float64(time.Second))
	}
	b.tokens -= float64(n)
	return true, 0
}

// RetryAfter is a Retry-After header value for wait: whole seconds rounded up, at least 1.
func RetryAfter(wait time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))
}
