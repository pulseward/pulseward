package errors

import (
	"math"
	"os"
	"strconv"
	"sync"
	"time"
)

// Per-project event rate limit: a token bucket per project.
// ponytail: in memory, per process: with N instances a project may send N x the rate. Move the
// buckets to Postgres (or sticky routing) when more than one instance serves ingestion.
const (
	defaultRate     = 50    // events per second and project, sustained; PULSEWARD_ERRORS_RATE_LIMIT
	maxRateProjects = 10000 // tracked projects; the map is reset when full
)

type limiter struct {
	mu          sync.Mutex
	rate, burst float64 // burst: bucket size, 10x rate
	buckets     map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(rate float64) *limiter {
	return &limiter{rate: rate, burst: 10 * rate, buckets: map[string]*bucket{}}
}

// envRate reads PULSEWARD_ERRORS_RATE_LIMIT (events per second and project, default 50, minimum 1).
func envRate() float64 {
	n, err := strconv.Atoi(os.Getenv("PULSEWARD_ERRORS_RATE_LIMIT"))
	if err != nil {
		return defaultRate
	}
	return float64(max(1, n))
}

// allow takes one token for project. When empty it returns false and the wait until the next token.
func (l *limiter) allow(project string, now time.Time) (bool, time.Duration) {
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
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
	}
	b.tokens--
	return true, 0
}
