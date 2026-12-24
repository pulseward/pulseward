// SPDX-License-Identifier: AGPL-3.0-only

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
	// Links: issue 2 (the target) has 15, issue 1 has 10 of which one repeats a URL of issue 2.
	e.exec(`INSERT INTO errors.issue_links (issue_id, url, created_at) SELECT $1, 'https://x.example/t' || g, now() - g * interval '1 hour'
		FROM generate_series(1, 15) g`, two)
	e.exec(`INSERT INTO errors.issue_links (issue_id, url, created_at) SELECT $1, 'https://x.example/o' || g, now() - g * interval '1 minute'
		FROM generate_series(1, 9) g`, one)
	e.exec(`INSERT INTO errors.issue_links (issue_id, url) VALUES ($1, 'https://x.example/t1')`, one)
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
	// The target keeps its 15 links and the newest 5 of the other's, without the repeated URL.
	if n := e.count(`SELECT count(*) FROM errors.issue_links WHERE issue_id = $1`, two); n != maxIssueLinks {
		t.Fatalf("%d links after merge", n)
	}
	if e.count(`SELECT count(*) FROM errors.issue_links WHERE issue_id = $1 AND url = ANY($2)`, two,
		[]string{"https://x.example/t1", "https://x.example/o1", "https://x.example/o5"}) != 3 ||
		e.count(`SELECT count(*) FROM errors.issue_links WHERE issue_id = ANY($1::uuid[]) AND url IN ('https://x.example/t1', 'https://x.example/o6')`,
			[]string{one, two}) != 1 {
		t.Fatal("merge kept the wrong links")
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

func TestAPIUnmerge(t *testing.T) {
	e := newAPIEnv(t)
	o, other := e.org("web", "api"), e.org("web")
	viewer, member := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember)
	p := o.projects["web"]
	now := time.Now().Add(-time.Hour)
	one := e.issue(p, 1, apiIssue{"A", "a", "error", "unresolved"})
	e.event(one, now, "production", "1.0", func(ev *Event) { ev.Exceptions[1].Value = "one" })
	two := e.issue(p, 2, apiIssue{"B", "b", "error", "resolved"})
	e.event(two, now, "staging", "0.9", nil)
	e.event(two, now, "staging", "0.9", func(ev *Event) { ev.User = map[string]any{"id": "u-2"} })
	three := e.issue(p, 3, apiIssue{"C", "c", "error", "unresolved"})
	e.event(three, now, "staging", "", nil)
	apiOther := e.issue(o.projects["api"], 1, apiIssue{"D", "d", "error", "unresolved"})
	e.exec(`INSERT INTO errors.issue_counters (project_id, last_number) VALUES ($1, 3)`, p)
	e.exec(`UPDATE errors.events ev SET fingerprint = i.fingerprint FROM errors.issues i WHERE ev.issue_id = i.id AND i.project_id = $1`, p)
	e.want("POST", o.base("web")+"/issues/merge", member, map[string]any{"issues": []string{"WEB-1", "WEB-2", "WEB-3"}}, 200)
	// An event without fingerprint stands for one merged before migration 0016.
	e.event(two, now, "production", "", nil)

	type list struct {
		Fingerprints []Fingerprint
		Unattributed int64
	}
	b := o.base("web") + "/issues/2"
	l := apiGet[list](e, b+"/fingerprints", viewer)
	if len(l.Fingerprints) != 3 || !l.Fingerprints[0].Primary || l.Fingerprints[0].Events != 2 || l.Unattributed != 1 {
		t.Fatalf("fingerprints %+v", l)
	}
	var fpOne, fpThree string
	for _, f := range l.Fingerprints[1:] {
		switch f.Title {
		case "TypeError: one":
			fpOne = f.ID
		case "TypeError: x is undefined":
			fpThree = f.ID
		}
	}
	if fpOne == "" || fpThree == "" {
		t.Fatalf("titles %+v", l.Fingerprints)
	}
	var apiFP string
	_ = e.pool.QueryRow(t.Context(), `SELECT encode(fingerprint, 'hex') FROM errors.issues WHERE id = $1`, apiOther).Scan(&apiFP)

	e.want("POST", b+"/unmerge", viewer, map[string]any{"fingerprints": []string{fpOne}}, 404)
	e.want("POST", b+"/unmerge", member, map[string]any{"fingerprints": []string{l.Fingerprints[0].ID}}, 422) // its own
	e.want("POST", b+"/unmerge", member, map[string]any{"fingerprints": []string{"zz"}}, 422)
	e.want("POST", b+"/unmerge", member, map[string]any{"fingerprints": []string{apiFP}}, 422) // another issue's
	// Another org: not a member, and its own issue 2 does not exist.
	e.want("GET", other.base("web")+"/issues/2/fingerprints", o.owner, nil, 404)
	e.want("POST", other.base("web")+"/issues/2/unmerge", other.owner, map[string]any{"fingerprints": []string{fpOne}}, 404)
	e.want("POST", o.base("web")+"/issues/2/unmerge", other.owner, map[string]any{"fingerprints": []string{fpOne}}, 404)

	var r struct{ Issue Issue }
	_ = json.Unmarshal(e.want("POST", b+"/unmerge", member, map[string]any{"fingerprints": []string{fpOne}}, 200), &r)
	if n := r.Issue; n.Number != 4 || n.EventCount != 1 || n.UserCount != 1 || n.Status != "unresolved" || n.Title != "TypeError: one" ||
		n.FirstRelease != "1.0" || n.LastRelease != "1.0" {
		t.Fatalf("new issue %+v", n)
	}
	d := apiGet[IssueDetail](e, b, member)
	envs := map[string]int64{}
	for _, x := range d.Environments {
		envs[x.Name] = x.EventCount
	}
	if d.Issue.EventCount != 4 || d.Issue.Status != "resolved" || envs["production"] != 1 || envs["staging"] != 3 {
		t.Fatalf("original %+v %+v", d.Issue, d.Environments)
	}
	if nd := apiGet[IssueDetail](e, o.base("web")+"/issues/4", member); len(nd.Environments) != 1 || nd.Environments[0].Name != "production" {
		t.Fatalf("new environments %+v", nd.Environments)
	}
	if l := apiGet[list](e, b+"/fingerprints", member); len(l.Fingerprints) != 2 {
		t.Fatalf("after unmerge %+v", l)
	}
	if l := apiGet[list](e, o.base("web")+"/issues/4/fingerprints", member); len(l.Fingerprints) != 1 || l.Fingerprints[0].ID != fpOne || !l.Fingerprints[0].Primary {
		t.Fatalf("new fingerprints %+v", l)
	}
	a := e.aud.events[len(e.aud.events)-1]
	if a.Action != "errors.issue.unmerged" || a.TargetID != two || a.Meta["newIssue"] != int64(4) {
		t.Fatalf("audit %+v", a)
	}
	// The last alias goes too: the issue keeps its own fingerprint.
	e.want("POST", b+"/unmerge", member, map[string]any{"fingerprints": []string{fpThree}}, 200)
	if l := apiGet[list](e, b+"/fingerprints", member); len(l.Fingerprints) != 1 || !l.Fingerprints[0].Primary {
		t.Fatalf("after second unmerge %+v", l)
	}
}

// New events with an unmerged fingerprint land in the new issue.
func TestIngestAfterUnmerge(t *testing.T) {
	e := setup(t)
	webKey, _, webID, _ := e.tenant()
	send := func(v string) {
		t.Helper()
		if r := e.send(envelopePath, webKey, envelopeOf(ev("UnmergeError", v, map[string]any{"fingerprint": []string{v}}))); r.code != 200 {
			t.Fatalf("%d %s", r.code, r.body)
		}
	}
	for _, v := range []string{"first", "second", "second"} {
		send(v)
	}
	var numbers []int64
	rows, _ := e.pool.Query(t.Context(), `SELECT number FROM errors.issues WHERE project_id = $1 AND type = 'UnmergeError' ORDER BY number`, webID)
	for rows.Next() {
		var n int64
		_ = rows.Scan(&n)
		numbers = append(numbers, n)
	}
	var primary int64
	if err := pgx.BeginFunc(t.Context(), e.pool, func(tx pgx.Tx) error {
		_, n, _, err := merge(t.Context(), tx, webID, numbers)
		primary = n
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var fp []byte
	_ = e.pool.QueryRow(t.Context(), `SELECT fingerprint FROM errors.issue_aliases WHERE project_id = $1`, webID).Scan(&fp)
	var newID string
	if err := pgx.BeginFunc(t.Context(), e.pool, func(tx pgx.Tx) error {
		_, id, _, err := unmerge(t.Context(), tx, webID, primary, [][]byte{fp})
		newID = id
		return err
	}); err != nil {
		t.Fatal(err)
	}
	send("first")
	if n := e.count(`SELECT event_count FROM errors.issues WHERE id = $1`, newID); n != 2 {
		t.Fatalf("new issue event_count %d", n)
	}
	if n := e.count(`SELECT event_count FROM errors.issues WHERE project_id = $1 AND number = $2`, webID, primary); n != 2 {
		t.Fatalf("original event_count %d", n)
	}
}

func TestMergeKeepsHighestLevel(t *testing.T) {
	a := newAlertEnv(t)
	for range 3 {
		a.ingest(a.key, ev("W", "w", map[string]any{"level": "warning"}))
	}
	a.ingest(a.key, ev("F", "f", map[string]any{"level": "fatal"}))
	a.want("POST", a.o.base("web")+"/issues/merge", a.o.owner, map[string]any{"issues": []string{"WEB-1", "WEB-2"}}, 200)
	var level string
	if err := a.pool.QueryRow(t.Context(), `SELECT level FROM errors.issues WHERE project_id = $1`, a.webID).Scan(&level); err != nil || level != "fatal" {
		t.Errorf("level %q %v", level, err)
	}
}

func TestKeepUserID(t *testing.T) {
	for payload, want := range map[string]string{
		`{"user":{"id":1234567890123456789}}`: "1234567890123456789",
		`{"user":{"id":42}}`:                  "42",
		`{"user":{"id":"a"}}`:                 "a",
		`{"user":{}}`:                         "",
	} {
		var raw map[string]any
		_ = json.Unmarshal([]byte(payload), &raw)
		keepUserID(raw, []byte(payload))
		if got := prim(raw["user"].(map[string]any)["id"]); got != want {
			t.Errorf("%s: %q", payload, got)
		}
	}
}
