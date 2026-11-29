// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestAPIComments(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web", "api")
	viewer, member, other, admin, outsider := e.member(o, kernel.RoleViewer), e.member(o, kernel.RoleMember),
		e.member(o, kernel.RoleMember), e.member(o, kernel.RoleAdmin), e.user()
	e.event(e.issue(o.projects["web"], 1, apiIssue{"T", "c", "error", "unresolved"}), time.Now(), "", "", nil)
	e.event(e.issue(o.projects["api"], 1, apiIssue{"T", "c", "error", "unresolved"}), time.Now(), "", "", nil)
	b := o.base("web") + "/issues/1/comments"

	e.want("POST", b, viewer, map[string]string{"body": "hi"}, 404)
	e.want("POST", b, outsider, map[string]string{"body": "hi"}, 404)
	e.want("POST", b, member, map[string]string{"body": "  "}, 422)
	e.want("POST", b, member, map[string]string{"body": strings.Repeat("x", maxCommentRunes+1)}, 422)
	e.want("POST", o.base("web")+"/issues/9/comments", member, map[string]string{"body": "hi"}, 404)
	var r struct{ Comment Comment }
	_ = json.Unmarshal(e.want("POST", b, member, map[string]string{"body": " Looks like the cache. "}, 201), &r)
	c := r.Comment
	if c.Body != "Looks like the cache." || !c.Mine || c.Author == nil || c.Author.ID != member || c.Author.Name != "Test" {
		t.Fatalf("comment %+v", c)
	}

	list := apiGet[struct{ Comments []Comment }](e, b, viewer).Comments
	if len(list) != 1 || list[0].ID != c.ID || list[0].Mine {
		t.Fatalf("list %+v", list)
	}
	e.want("GET", b, outsider, nil, 404)
	// Another project's issue 1 has no comments, and its URL cannot reach this comment.
	if l := apiGet[struct{ Comments []Comment }](e, o.base("api")+"/issues/1/comments", o.owner).Comments; len(l) != 0 {
		t.Fatalf("other project sees %+v", l)
	}
	e.want("PATCH", o.base("api")+"/issues/1/comments/"+c.ID, member, map[string]string{"body": "x"}, 404)
	e.want("DELETE", o.base("api")+"/issues/1/comments/"+c.ID, o.owner, nil, 404)

	// Only the author edits; another member cannot edit or delete; admins may delete (audited).
	e.want("PATCH", b+"/"+c.ID, other, map[string]string{"body": "x"}, 404)
	e.want("DELETE", b+"/"+c.ID, other, nil, 404)
	_ = json.Unmarshal(e.want("PATCH", b+"/"+c.ID, member, map[string]string{"body": "edited"}, 200), &r)
	if r.Comment.Body != "edited" || !r.Comment.UpdatedAt.After(r.Comment.CreatedAt) {
		t.Fatalf("edit %+v", r.Comment)
	}
	e.want("DELETE", b+"/"+c.ID, admin, nil, 204)
	if a := e.aud.events[len(e.aud.events)-1]; a.Action != "errors.comment.deleted" || a.TargetID != c.ID || a.Meta["author"] != member {
		t.Fatalf("audit %+v", a)
	}
	e.want("DELETE", b+"/"+c.ID, admin, nil, 404)

	// Own comments are deleted without audit.
	_ = json.Unmarshal(e.want("POST", b, member, map[string]string{"body": "again"}, 201), &r)
	n := len(e.aud.events)
	e.want("DELETE", b+"/"+r.Comment.ID, member, nil, 204)
	if len(e.aud.events) != n {
		t.Fatal("own delete audited")
	}
	e.want("DELETE", b+"/not-a-uuid", member, nil, 404)
}
