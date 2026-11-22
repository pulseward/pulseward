package errors

import (
	"math"
	"sync"
	"time"
)

// Per-project event rate limit: a token bucket per project.
// ponytail: in memory, per process: with N instances a project may send N x rateLimit. Move the
// buckets to Postgres (or sticky routing) when more than one instance serves ingestion.
const (
	rateLimit       = 50.0  // events per second, sustained
	rateBurst       = 500.0 // bucket size
	maxRateProjects = 10000 // tracked projects; the map is reset when full
)

type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter() *limiter { return &limiter{buckets: map[string]*bucket{}} }

// allow takes one token for project. When empty it returns false and the wait until the next token.
func (l *limiter) allow(project string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[project]
	if b == nil {
		if len(l.buckets) >= maxRateProjects {
			clear(l.buckets) // ponytail: everyone gets a fresh burst; evict idle buckets if this is ever hit
		}
		b = &bucket{tokens: rateBurst, at: now}
		l.buckets[project] = b
	}
	b.tokens = math.Min(rateBurst, b.tokens+now.Sub(b.at).Seconds()*rateLimit)
	b.at = now
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / rateLimit * float64(time.Second))
	}
	b.tokens--
	return true, 0
}
