package errors

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

func TestAPIAssignAndBulk(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web", "api")
	viewer, member, admin, outsider := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember), e.member(o, kernel.RoleAdmin), e.user()
	p := o.projects["web"]
	for n := int64(1); n <= 3; n++ {
		e.event(e.issue(p, n, apiIssue{"T", "c", "error", "unresolved"}), time.Now(), "", "", nil)
	}
	otherID := e.issue(o.projects["api"], 1, apiIssue{"T", "c", "error", "unresolved"})
	b := o.base("web")

	// Assign one issue: only to members who can see the project.
	e.want("PATCH", b+"/issues/1", viewer, map[string]any{"assignee": member}, 404)
	e.want("PATCH", b+"/issues/1", member, map[string]any{"assignee": outsider}, 422)
	e.want("PATCH", b+"/issues/1", member, map[string]any{"assignee": "nope"}, 422)
	e.want("PATCH", b+"/issues/1", member, map[string]any{}, 422)
	var r struct{ Issue Issue }
	_ = json.Unmarshal(e.want("PATCH", b+"/issues/1", member, map[string]any{"assignee": viewer}, 200), &r)
	if r.Issue.Assignee == nil || r.Issue.Assignee.ID != viewer || r.Issue.Assignee.Email == "" || r.Issue.Status != "unresolved" {
		t.Fatalf("assignee %+v", r.Issue)
	}
	d := apiGet[IssueDetail](e, b+"/issues/1", viewer)
	if d.Issue.Assignee == nil || d.Issue.Assignee.ID != viewer {
		t.Fatalf("detail assignee %+v", d.Issue.Assignee)
	}

	q := func(user, s string) []int64 {
		got := numbers(apiGet[issuePage](e, b+"/issues?q="+url.QueryEscape(s), user).Issues)
		slices.Sort(got)
		return got
	}
	if got := q(viewer, "assigned:me"); !slices.Equal(got, []int64{1}) {
		t.Fatalf("assigned:me %v", got)
	}
	if got := q(member, "assigned:me"); len(got) != 0 {
		t.Fatalf("assigned:me as another user %v", got)
	}
	if got := q(member, "is:unassigned"); !slices.Equal(got, []int64{2, 3}) {
		t.Fatalf("is:unassigned %v", got)
	}
	if got := q(member, "assigned:"+viewer); !slices.Equal(got, []int64{1}) {
		t.Fatalf("assigned:<id> %v", got)
	}

	// Bulk: numbers of another project are not touched (number 1 exists there too).
	var u struct{ Updated int }
	_ = json.Unmarshal(e.want("PATCH", b+"/issues", member, map[string]any{"numbers": []int64{1, 2, 99}, "status": "resolved", "assignee": ""}, 200), &u)
	if u.Updated != 2 {
		t.Fatalf("updated %d", u.Updated)
	}
	if got := q(member, "is:resolved is:unassigned"); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("after bulk %v", got)
	}
	if e.count(`SELECT count(*) FROM errors.issues WHERE id = $1 AND status = 'unresolved'`, otherID) != 1 {
		t.Fatal("bulk update reached another project")
	}
	e.want("PATCH", b+"/issues", viewer, map[string]any{"numbers": []int64{3}, "status": "resolved"}, 404)
	e.want("PATCH", b+"/issues", member, map[string]any{"numbers": []int64{}, "status": "resolved"}, 422)
	e.want("PATCH", b+"/issues", member, map[string]any{"numbers": []int64{3}, "status": "open"}, 422)
	e.want("PATCH", b+"/issues", outsider, map[string]any{"numbers": []int64{3}, "status": "resolved"}, 404)

	// Bulk delete: admins only, this project only, audited per issue.
	e.want("DELETE", b+"/issues?numbers=1,2", member, nil, 404)
	e.want("DELETE", b+"/issues?numbers=1,x", admin, nil, 422)
	e.want("DELETE", b+"/issues", admin, nil, 422)
	var del struct{ Deleted int }
	_ = json.Unmarshal(e.want("DELETE", b+"/issues?numbers=1,2,99", admin, nil, 200), &del)
	if del.Deleted != 2 {
		t.Fatalf("deleted %d", del.Deleted)
	}
	if e.count(`SELECT count(*) FROM errors.issues WHERE id = $1`, otherID) != 1 {
		t.Fatal("bulk delete reached another project")
	}
	var audited int
	for _, a := range e.aud.events {
		if a.Action == "errors.issue.deleted" && a.ProjectID == p {
			audited++
		}
	}
	if audited != 2 {
		t.Fatalf("%d delete audits", audited)
	}
}
