// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"
)

// Checking that blocks reach an app: events arriving prove only the reporting side. The SDK says on
// each policy fetch how many requests it checked since the last one (X-Pulseward-Guarded), and the
// policy carries a per-project test token: a guarded request with X-Pulseward-Test: <token> is
// refused with 403 and reported as access.blocked with reason "test". The coverage answer shows
// both (policy picked up, requests guarded, blocking works) and the token for the curl command.

const guardedHeader = "X-Pulseward-Guarded"

// testToken is the project's self-test token: keyed by PULSEWARD_SECRET_KEY, stable, nothing stored.
// It only lets a request get itself refused, so it is shown to everyone who sees the coverage.
func (m *Module) testToken(projectID string) string {
	h := hmac.New(sha256.New, m.testKey)
	h.Write([]byte(projectID))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// noteFetch records the policy fetch and, when the SDK checked requests since its last one, that
// guarding runs. At most one write a minute per project; errors are logged, never returned.
func (m *Module) noteFetch(ctx context.Context, r *http.Request, projectID string) {
	n, _ := strconv.Atoi(r.Header.Get(guardedHeader))
	_, err := m.deps.Pool.Exec(ctx, `INSERT INTO security.policy_fetches (project_id, fetched_at, guarded_at)
		VALUES ($1, now(), CASE WHEN $2 THEN now() END)
		ON CONFLICT (project_id) DO UPDATE SET fetched_at = now(), guarded_at = COALESCE(EXCLUDED.guarded_at, policy_fetches.guarded_at)
		WHERE policy_fetches.fetched_at < now() - interval '1 minute'
			OR ($2 AND (policy_fetches.guarded_at IS NULL OR policy_fetches.guarded_at < now() - interval '1 minute'))`, projectID, n > 0)
	if err != nil {
		m.deps.Log.Error("security: record policy fetch", "project", projectID, "err", err)
	}
}

type policyFetch struct{ fetched, guarded *time.Time }

// policyFetches returns the last fetch and guarded times per project ID.
func (m *Module) policyFetches(ctx context.Context, ids []string) (map[string]policyFetch, error) {
	rows, err := m.deps.Pool.Query(ctx, `SELECT project_id::text, fetched_at, guarded_at FROM security.policy_fetches WHERE project_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]policyFetch{}
	for rows.Next() {
		var id string
		var f policyFetch
		if err := rows.Scan(&id, &f.fetched, &f.guarded); err != nil {
			return nil, err
		}
		out[id] = f
	}
	return out, rows.Err()
}
