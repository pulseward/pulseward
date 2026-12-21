// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"hash/maphash"
	"slices"
	"strings"
	"sync"
	"time"
)

// Release health: the sessions Sentry SDKs report (envelope items session and sessions,
// https://develop.sentry.dev/sdk/telemetry/sessions/) are counted per release, environment and UTC
// day of arrival (errors.release_sessions), for the crash-free rate of the release views. A session
// counts once started (init) and as crashed when it ended in a crash or an unhandled error: the
// browser SDK calls the latter unhandled (crashed before v10), server SDKs always crashed. No session is
// stored by itself, so sampling, quotas and rate limits of events do not apply. Sessions without a
// release are ignored. They are not checked against the inbound filters.
//
// The DSN is public: counts are bounded per item, new releases and environments per project and day.

const (
	sessionFlushEvery  = 10 * time.Second
	maxSessionKeys     = 200       // release and environment pairs per project between two flushes
	maxSessionRows     = 1000      // rows per project and day after which only known pairs are counted
	maxSessionCount    = 1_000_000 // per item
	maxCrashedSessions = 50_000    // remembered to count a crashed session sent again once, twice this at most
)

type sessionItem struct {
	SID    string `json:"sid"`
	Init   bool   `json:"init"`
	Status string `json:"status"`
	Attrs  struct {
		Release     string `json:"release"`
		Environment string `json:"environment"`
	} `json:"attrs"`
	Aggregates []struct {
		Exited    float64 `json:"exited"`
		Errored   float64 `json:"errored"`
		Abnormal  float64 `json:"abnormal"`
		Unhandled float64 `json:"unhandled"`
		Crashed   float64 `json:"crashed"`
	} `json:"aggregates"`
}

type sessionKey struct{ day, release, environment string }

type sessionCount struct{ sessions, crashed int64 }

var sessionCounts = struct {
	sync.Mutex
	m map[string]map[sessionKey]sessionCount // by project
}{m: map[string]map[sessionKey]sessionCount{}}

// crashedSessions remembers the last crashed session IDs: the browser SDK sends an ended session
// again when the user or the route changes.
// ponytail: per process, so a restart or a second instance may count such a session twice.
var crashedSessions = struct {
	sync.Mutex
	seed      maphash.Seed
	now, prev map[uint64]struct{}
}{seed: maphash.MakeSeed(), now: map[uint64]struct{}{}}

// firstCrash reports whether the session's crash was not counted yet.
func firstCrash(projectID, sid string) bool {
	if sid == "" {
		return true
	}
	c := &crashedSessions
	h := maphash.String(c.seed, projectID+" "+sid)
	c.Lock()
	defer c.Unlock()
	if _, ok := c.now[h]; ok {
		return false
	}
	if _, ok := c.prev[h]; ok {
		return false
	}
	if len(c.now) >= maxCrashedSessions {
		c.now, c.prev = map[uint64]struct{}{}, c.now
	}
	c.now[h] = struct{}{}
	return true
}

// countSessions counts a session or sessions item; a malformed one is ignored.
func countSessions(projectID string, payload []byte, now time.Time) {
	var in sessionItem
	if json.Unmarshal(payload, &in) != nil {
		return
	}
	k := sessionKey{now.UTC().Format(time.DateOnly), cutRunes(str(in.Attrs.Release), maxNameRunes), cutRunes(str(in.Attrs.Environment), maxNameRunes)}
	if k.release == "" {
		return
	}
	if k.environment == "" {
		k.environment = "production" // as normalize does for events
	}
	var c sessionCount
	if in.Aggregates != nil {
		n := func(v float64) int64 { return int64(min(max(v, 0), maxSessionCount)) }
		for _, a := range in.Aggregates {
			crashed := n(a.Crashed) + n(a.Unhandled)
			c.crashed += crashed
			c.sessions += crashed + n(a.Exited) + n(a.Errored) + n(a.Abnormal)
		}
		c = sessionCount{min(c.sessions, maxSessionCount), min(c.crashed, maxSessionCount)}
	} else {
		c.sessions = int64(b2i(in.Init))
		if in.Status == "crashed" || in.Status == "unhandled" {
			c.crashed = int64(b2i(firstCrash(projectID, in.SID)))
		}
	}
	if c == (sessionCount{}) {
		return
	}
	sessionCounts.Lock()
	addSessions(projectID, k, c)
	sessionCounts.Unlock()
}

// addSessions adds c to the buffer (locked by the caller), except for new pairs beyond maxSessionKeys.
func addSessions(projectID string, k sessionKey, c sessionCount) {
	p := sessionCounts.m[projectID]
	if p == nil {
		p = map[sessionKey]sessionCount{}
		sessionCounts.m[projectID] = p
	}
	o, ok := p[k]
	if !ok && len(p) >= maxSessionKeys {
		return
	}
	p[k] = sessionCount{o.sessions + c.sessions, o.crashed + c.crashed}
}

// flushSessions writes the buffered counts, one statement per project; those that failed are put
// back, except a deleted project's.
func (m *Module) flushSessions(ctx context.Context) error {
	sessionCounts.Lock()
	buf := sessionCounts.m
	sessionCounts.m = map[string]map[sessionKey]sessionCount{}
	sessionCounts.Unlock()
	var errs []error
	for project, counts := range buf {
		err := m.writeSessions(ctx, project, counts)
		if err == nil || isForeignKey(err) {
			continue
		}
		errs = append(errs, err)
		sessionCounts.Lock()
		for k, c := range counts {
			addSessions(project, k, c)
		}
		sessionCounts.Unlock()
	}
	return stderrors.Join(errs...)
}

// writeSessions also creates the release (a healthy one has no events) and keeps its last_seen
// current. Rows are written in key order, so concurrent flushes cannot deadlock.
func (m *Module) writeSessions(ctx context.Context, projectID string, counts map[sessionKey]sessionCount) error {
	keys := make([]sessionKey, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b sessionKey) int {
		return cmp.Or(strings.Compare(a.release, b.release), strings.Compare(a.day, b.day), strings.Compare(a.environment, b.environment))
	})
	var days, releases, envs []string
	var sessions, crashed []int64
	for _, k := range keys {
		c := counts[k]
		days, releases, envs = append(days, k.day), append(releases, k.release), append(envs, k.environment)
		sessions, crashed = append(sessions, c.sessions), append(crashed, c.crashed)
	}
	_, err := m.deps.Pool.Exec(ctx, `WITH c AS MATERIALIZED (
			SELECT c.* FROM unnest($2::date[], $3::text[], $4::text[], $5::bigint[], $6::bigint[]) WITH ORDINALITY AS c(day, release, environment, sessions, crashed, n)
			WHERE (SELECT count(*) FROM errors.release_sessions s WHERE s.project_id = $1 AND s.day = c.day) < $7
				OR EXISTS (SELECT 1 FROM errors.release_sessions s WHERE s.project_id = $1 AND s.day = c.day
					AND s.release = c.release AND s.environment = c.environment)),
		r AS (INSERT INTO errors.releases AS r (project_id, version, first_seen, last_seen, event_count)
			SELECT $1, release, now(), now(), 0 FROM c GROUP BY release ORDER BY min(n)
			ON CONFLICT (project_id, version) DO UPDATE SET last_seen = GREATEST(r.last_seen, EXCLUDED.last_seen))
		INSERT INTO errors.release_sessions AS s (project_id, day, release, environment, sessions, crashed)
		SELECT $1, day, release, environment, sessions, crashed FROM c ORDER BY n
		ON CONFLICT (project_id, day, release, environment) DO UPDATE SET sessions = s.sessions + EXCLUDED.sessions,
			crashed = s.crashed + EXCLUDED.crashed`, projectID, days, releases, envs, sessions, crashed, maxSessionRows)
	if err != nil {
		return fmt.Errorf("write sessions: %w", err)
	}
	return nil
}

func (m *Module) runSessions(ctx context.Context) {
	t := time.NewTicker(sessionFlushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := m.flushSessions(context.WithoutCancel(ctx)); err != nil {
				m.deps.Log.Error("errors sessions", "err", err)
			}
			return
		case <-t.C:
		}
		if err := m.flushSessions(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("errors sessions", "err", err)
		}
	}
}
