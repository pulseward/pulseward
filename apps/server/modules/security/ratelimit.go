package security

import (
	"math"
	"sync"
	"time"
)

// Per-project item rate limit: a token bucket per project, one token per log record, span or data
// point. A request is admitted whole or not at all.
// ponytail: in memory, per process (N instances admit N x the rate); move to Postgres or sticky
// routing when more than one instance serves ingestion.
const maxRateProjects = 10000

type limiter struct {
	mu          sync.Mutex
	rate, burst float64
	buckets     map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(rate float64) *limiter {
	return &limiter{rate: rate, burst: rate * 10, buckets: map[string]*bucket{}}
}

// allow takes n tokens for project. When short it returns false and the wait until n are there
// (a request larger than the burst is admitted on a full bucket, so it can never starve).
func (l *limiter) allow(project string, n int, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[project]
	if b == nil {
		if len(l.buckets) >= maxRateProjects {
			clear(l.buckets) // ponytail: everyone gets a fresh burst; evict idle buckets if this is ever hit
		}
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[project] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	b.at = now
	need := math.Min(float64(n), l.burst)
	if b.tokens < need {
		return false, time.Duration((need - b.tokens) / l.rate * float64(time.Second))
	}
	b.tokens -= float64(n)
	return true, 0
}
