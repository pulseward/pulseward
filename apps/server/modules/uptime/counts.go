// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// The checks of the last 24 hours, counted from the raw results (a day's rows per monitor), are
// read by every poll of the monitor list and every metrics scrape: counted once per countTTL and
// monitor, and again after a status change seen by this instance.

const (
	countTTL = time.Minute
	countMax = 20000 // monitors cached; cleared when full
)

type dayCount struct {
	ok, total int
	at        time.Time
}

type countCache struct {
	mu sync.Mutex
	m  map[string]dayCount
}

func (c *countCache) drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, id)
}

// counts24h returns the passed (or tolerated) and all checks of each monitor's last 24 hours.
func (m *Module) counts24h(ctx context.Context, ids []string) (map[string]dayCount, error) {
	now := time.Now()
	out := make(map[string]dayCount, len(ids))
	var miss []string
	m.counts.mu.Lock()
	for _, id := range ids {
		if n, ok := m.counts.m[id]; ok && now.Sub(n.at) < countTTL {
			out[id] = n
		} else {
			miss = append(miss, id)
		}
	}
	m.counts.mu.Unlock()
	if len(miss) == 0 {
		return out, nil
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT x.id::text, s.ok, s.total FROM unnest($1::uuid[]) AS x(id)
		CROSS JOIN LATERAL (SELECT count(*) FILTER (WHERE status <> 0)::int AS ok, count(*)::int AS total FROM uptime.check_results
			WHERE monitor_id = x.id AND checked_at > now() - interval '24 hours') s`, miss)
	var id string
	n := dayCount{at: now}
	if _, err := pgx.ForEachRow(rows, []any{&id, &n.ok, &n.total}, func() error { out[id] = n; return nil }); err != nil {
		return nil, fmt.Errorf("24 h counts: %w", err)
	}
	m.counts.mu.Lock()
	defer m.counts.mu.Unlock()
	if m.counts.m == nil || len(m.counts.m)+len(miss) > countMax {
		m.counts.m = map[string]dayCount{}
	}
	for _, id := range miss[:min(len(miss), countMax)] {
		m.counts.m[id] = out[id]
	}
	return out, nil
}
