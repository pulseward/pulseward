// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"strings"
	"testing"
)

// Only inactive unresolved issues of projects with the setting are resolved; a later event is a regression.
func TestAutoResolve(t *testing.T) {
	a := newAlertEnv(t)
	base := "/api/v1/orgs/" + a.o.slug + "/projects/"
	path := base + "web/errors/auto-resolve"
	for _, typ := range []string{"Old", "Fresh", "Reopened", "Ignored"} {
		a.ingest(a.key, ev(typ, "x", nil))
	}
	a.exec(`UPDATE errors.issues SET last_seen = now() - interval '15 days' WHERE project_id = $1 AND type <> 'Fresh'`, a.webID)
	a.exec(`UPDATE errors.issues SET status_changed_at = now() - interval '1 day' WHERE project_id = $1 AND type = 'Reopened'`, a.webID)
	a.exec(`UPDATE errors.issues SET status = 'ignored' WHERE project_id = $1 AND type = 'Ignored'`, a.webID)
	other := a.issue(a.o.projects["api"], 1, apiIssue{title: "other", level: "error", status: "unresolved"})
	a.exec(`UPDATE errors.issues SET last_seen = now() - interval '400 days' WHERE id = $1`, other)
	resolved := func() int64 {
		t.Helper()
		if _, err := a.m.autoResolve(t.Context()); err != nil {
			t.Fatal(err)
		}
		return a.raw(t, `SELECT count(*) FROM errors.issues WHERE project_id = $1 AND status = 'resolved'`)
	}
	if got := apiGet[AutoResolve](a.apiEnv, path, a.o.owner); got.Days != 0 || resolved() != 0 {
		t.Fatalf("on by default: %+v", got)
	}

	a.want("PUT", path, a.o.owner, map[string]any{"days": 366}, 422)
	a.want("PUT", path, a.o.owner, map[string]any{"days": -1}, 422)
	a.want("PUT", path, a.o.owner, map[string]any{"days": 14}, 200)
	if got := apiGet[AutoResolve](a.apiEnv, path, a.o.owner); got.Days != 14 || !strings.Contains(a.aud.json(), "errors.auto_resolve.updated") {
		t.Fatalf("saved %+v", got)
	}
	if n := resolved(); n != 1 {
		t.Fatalf("resolved %d issues, want 1", n)
	}
	old := a.number(t, "Old")
	if st, kinds, _ := a.state(t, old); st != "resolved" || kinds[0] != "resolved" {
		t.Fatalf("old issue: %s %v", st, kinds)
	}
	if got := a.raw(t, `SELECT count(*) FROM errors.issues i JOIN errors.issue_activity h ON h.issue_id = i.id
		WHERE i.project_id = $1 AND h.user_id IS NULL AND h.data = '{"inactiveDays": 14}'`); got != 1 {
		t.Fatalf("activity entries %d", got)
	}
	a.ingest(a.key, ev("Old", "x", nil))
	if st, kinds, _ := a.state(t, old); st != "unresolved" || kinds[0] != "regression" {
		t.Fatalf("new event: %s %v", st, kinds)
	}
	var untouched string
	if err := a.pool.QueryRow(t.Context(), `SELECT status FROM errors.issues WHERE id = $1`, other).Scan(&untouched); err != nil || untouched != "unresolved" {
		t.Fatalf("other project: %s %v", untouched, err)
	}

	// Off again; viewers and other orgs cannot see or change it.
	a.want("PUT", path, a.o.owner, map[string]any{"days": 0}, 200)
	a.exec(`UPDATE errors.issues SET last_seen = now() - interval '90 days', status_changed_at = NULL WHERE project_id = $1`, a.webID)
	if n := resolved(); n != 0 {
		t.Fatalf("resolved while off: %d", n)
	}
	viewer := a.member(a.o, "viewer")
	a.want("GET", path, viewer, nil, 404)
	a.want("PUT", path, viewer, map[string]any{"days": 1}, 404)
	a.want("PUT", path, a.org("web").owner, map[string]any{"days": 1}, 404)
}
