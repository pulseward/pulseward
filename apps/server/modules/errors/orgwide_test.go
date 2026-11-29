// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// The dashboard API is org-wide: lists span the projects the user may see, ?project narrows them,
// issues are addressed by short ID, and projects the user lacks the route's permission on stay hidden.
func TestAPIOrgWide(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web", "api")
	now := time.Now()
	w1 := e.issue(o.projects["web"], 1, apiIssue{"Web one", "a", "error", "unresolved"})
	e.event(w1, now, "production", "1.0", nil)
	a1 := e.issue(o.projects["api"], 1, apiIssue{"Api one", "b", "error", "unresolved"})
	e.event(a1, now, "staging", "2.0", nil)
	base := "/api/v1/orgs/" + o.slug + "/errors"
	u := o.owner

	key := func(list []Issue) []string {
		out := []string{}
		for _, i := range list {
			out = append(out, i.Project+"-"+i.Title)
		}
		slices.Sort(out)
		return out
	}
	if got := key(apiGet[issuePage](e, base+"/issues", u).Issues); !slices.Equal(got, []string{"api-Api one", "web-Web one"}) {
		t.Fatalf("unfiltered issues %v", got)
	}
	if got := key(apiGet[issuePage](e, base+"/issues?project=api", u).Issues); !slices.Equal(got, []string{"api-Api one"}) {
		t.Fatalf("filtered issues %v", got)
	}
	if got := key(apiGet[issuePage](e, base+"/issues?project=api&project=web", u).Issues); len(got) != 2 {
		t.Fatalf("two projects %v", got)
	}
	e.want("GET", base+"/issues?project=nope", u, nil, 404)
	e.want("GET", base+"/issues", e.user(), nil, 404) // not a member

	if ov := apiGet[Overview](e, base+"/overview", u); ov.Unresolved != 2 || ov.Events24h != 2 || len(ov.TopIssues) != 2 {
		t.Fatalf("overview %+v", ov)
	}
	evs := apiGet[eventPage](e, base+"/events", u).Events
	if len(evs) != 2 || evs[0].Project == "" || evs[0].Project == evs[1].Project {
		t.Fatalf("events %+v", evs)
	}
	var rel struct{ Releases []Release }
	_ = json.Unmarshal(e.want("GET", base+"/releases", u, nil, 200), &rel)
	if len(rel.Releases) != 2 || rel.Releases[0].Project == rel.Releases[1].Project {
		t.Fatalf("releases %+v", rel.Releases)
	}

	// Short IDs name the project; case does not matter; unknown ones are 404.
	if d := apiGet[IssueDetail](e, base+"/issues/API-1", u); d.Issue.Title != "Api one" || d.Issue.Project != "api" {
		t.Fatalf("API-1 = %+v", d.Issue)
	}
	if d := apiGet[IssueDetail](e, base+"/issues/web-1", u); d.Issue.Title != "Web one" {
		t.Fatalf("web-1 = %+v", d.Issue)
	}
	for _, bad := range []string{"WEB-2", "NOPE-1", "1", "WEB-", "-1", "WEB-1x"} {
		e.want("GET", base+"/issues/"+bad, u, nil, 404)
	}
	// A filter that excludes the issue's project hides it.
	e.want("GET", base+"/issues/API-1?project=web", u, nil, 404)

	// A viewer may manage issues of web only: api's stay hidden from manage routes.
	viewer := e.member(o, kernel.RoleViewer)
	e.exec(`INSERT INTO tenancy.grants (org_id, user_id, permission, project_id) VALUES ($1, $2, 'errors.issues.manage', $3)`,
		o.id, viewer, o.projects["web"])
	e.want("PATCH", base+"/issues/API-1", viewer, map[string]string{"status": "resolved"}, 404)
	e.want("PATCH", base+"/issues?project=api", viewer, map[string]any{"issues": []string{"API-1"}, "status": "resolved"}, 404)
	var up struct{ Updated int }
	_ = json.Unmarshal(e.want("PATCH", base+"/issues", viewer, map[string]any{"issues": []string{"WEB-1", "API-1"}, "status": "resolved"}, 200), &up)
	if up.Updated != 1 || e.count(`SELECT count(*) FROM errors.issues WHERE id = $1 AND status = 'unresolved'`, a1) != 1 {
		t.Fatalf("bulk across projects updated %d", up.Updated)
	}
	e.want("POST", base+"/issues/API-1/comments", viewer, map[string]string{"body": "hi"}, 404)
	e.want("POST", base+"/issues/WEB-1/comments", viewer, map[string]string{"body": "hi"}, 201)
	// ...but sees both for reading.
	if got := key(apiGet[issuePage](e, base+"/issues?status=all", viewer).Issues); len(got) != 2 {
		t.Fatalf("viewer issues %v", got)
	}
	// Merging needs issues of one project.
	e.want("POST", base+"/issues/merge", u, map[string]any{"issues": []string{"WEB-1", "API-1"}}, 422)
}
