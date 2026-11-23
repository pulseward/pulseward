package errors

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestAPIMerge(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web", "api")
	viewer, member := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember)
	p := o.projects["web"]
	now := time.Now().Add(-time.Hour)
	one := e.issue(p, 1, apiIssue{"A", "a", "error", "unresolved"})
	e.event(one, now, "production", "1.0", nil)
	two := e.issue(p, 2, apiIssue{"B", "b", "error", "resolved"})
	e.event(two, now.Add(-time.Minute), "staging", "0.9", nil)
	e.event(two, now.Add(time.Minute), "production", "1.1", nil)
	e.exec(`INSERT INTO errors.issue_users (issue_id, user_key) VALUES ($1, 'u1'), ($2, 'u1'), ($2, 'u2')`, one, two)
	e.exec(`INSERT INTO errors.issue_comments (issue_id, project_id, body) VALUES ($1, $2, 'note')`, one, p)
	otherID := e.issue(o.projects["api"], 3, apiIssue{"C", "c", "error", "unresolved"})
	b := o.base("web") + "/issues/merge"

	e.want("POST", b, viewer, map[string]any{"issues": []string{"WEB-1", "WEB-2"}}, 404)
	e.want("POST", b, member, map[string]any{"issues": []string{"WEB-1"}}, 422)
	e.want("POST", b, member, map[string]any{"issues": []string{"WEB-1", "API-3"}}, 422) // API-3 is another project's
	var r struct{ Issue Issue }
	_ = json.Unmarshal(e.want("POST", b, member, map[string]any{"issues": []string{"WEB-1", "WEB-2"}}, 200), &r)
	// Issue 2 has more events: it absorbs issue 1 and keeps its own status.
	iss := r.Issue
	if iss.Number != 2 || iss.EventCount != 3 || iss.UserCount != 2 || iss.Status != "resolved" ||
		iss.FirstRelease != "0.9" || iss.LastRelease != "1.1" || !iss.FirstSeen.Equal(now.Add(-time.Minute).Truncate(time.Microsecond)) {
		t.Fatalf("merged %+v", iss)
	}
	e.want("GET", o.base("web")+"/issues/1", member, nil, 404)
	d := apiGet[IssueDetail](e, o.base("web")+"/issues/2", member)
	envs := map[string]int64{}
	for _, x := range d.Environments {
		envs[x.Name] = x.EventCount
	}
	if envs["production"] != 2 || envs["staging"] != 1 {
		t.Fatalf("environments %+v", d.Environments)
	}
	if e.count(`SELECT count(*) FROM errors.issue_comments WHERE issue_id = $1`, two) != 1 {
		t.Fatal("comment not moved")
	}
	if e.count(`SELECT count(*) FROM errors.issues WHERE id = $1`, otherID) != 1 {
		t.Fatal("other project touched")
	}
	a := e.aud.events[len(e.aud.events)-1]
	if a.Action != "errors.issue.merged" || a.TargetID != two || !slices.Equal(a.Meta["merged"].([]int64), []int64{1}) {
		t.Fatalf("audit %+v", a)
	}
}

// New events with a merged issue's fingerprint land in the issue it was merged into.
func TestIngestAfterMerge(t *testing.T) {
	e := setup(t)
	webKey, _, webID, _ := e.tenant()
	for _, v := range []string{"first", "second", "second"} {
		if r := e.send(envelopePath, webKey, envelopeOf(ev("MergeError", v, map[string]any{"fingerprint": []string{v}}))); r.code != 200 {
			t.Fatalf("%d %s", r.code, r.body)
		}
	}
	var numbers []int64
	rows, _ := e.pool.Query(t.Context(), `SELECT number FROM errors.issues WHERE project_id = $1 AND type = 'MergeError' ORDER BY number`, webID)
	for rows.Next() {
		var n int64
		_ = rows.Scan(&n)
		numbers = append(numbers, n)
	}
	if len(numbers) != 2 {
		t.Fatalf("issues %v", numbers)
	}
	if err := pgx.BeginFunc(t.Context(), e.pool, func(tx pgx.Tx) error {
		_, _, _, err := merge(t.Context(), tx, webID, numbers)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := e.send(envelopePath, webKey, envelopeOf(ev("MergeError", "first", map[string]any{"fingerprint": []string{"first"}}))); r.code != 200 {
		t.Fatalf("%d %s", r.code, r.body)
	}
	if n := e.count(`SELECT count(*) FROM errors.issues WHERE project_id = $1 AND type = 'MergeError'`, webID); n != 1 {
		t.Fatalf("%d issues after merge and new event", n)
	}
	if n := e.count(`SELECT event_count FROM errors.issues WHERE project_id = $1 AND type = 'MergeError'`, webID); n != 4 {
		t.Fatalf("event_count %d", n)
	}
}
