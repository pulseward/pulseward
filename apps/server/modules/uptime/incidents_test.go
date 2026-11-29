// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import "testing"

func TestIncidentAssignee(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "Cron", "type": "heartbeat", "interval": 60})["monitor"].(map[string]any)
	var id string
	if err := e.pool.QueryRow(t.Context(), `INSERT INTO uptime.incidents (project_id, monitor_id, kind, cause, started_at)
		VALUES ($1, $2, 'down', 'No heartbeat', now()) RETURNING id::text`, p.id, mon["id"]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := p.api("/incidents/" + id)

	inc := e.must(200, "PATCH", path, p.owner, map[string]any{"assignee": "me"})["incident"].(map[string]any)
	if a, _ := inc["assignee"].(map[string]any); a == nil || a["id"] != p.owner || a["name"] != "Test" {
		t.Fatalf("assigned: %v", inc)
	}
	if l := e.must(200, "GET", p.api("/incidents?status=open&assignee=me"), p.owner, nil)["incidents"].([]any); len(l) != 1 {
		t.Fatalf("assignee=me: %v", l)
	}
	if l := e.must(200, "GET", p.api("/incidents?assignee=none"), p.owner, nil)["incidents"].([]any); len(l) != 0 {
		t.Fatalf("assignee=none: %v", l)
	}

	// A viewer may not assign; a member may, but only to someone who can see the project.
	viewer := e.member(p, "viewer")
	if code, _ := e.do("PATCH", path, viewer, map[string]any{"assignee": "me"}); code != 404 {
		t.Fatalf("viewer assign: %d", code)
	}
	member := e.member(p, "member")
	if code, body := e.do("PATCH", path, member, map[string]any{"assignee": e.user()}); code != 422 {
		t.Fatalf("stranger as assignee: %d %s", code, body)
	}
	inc = e.must(200, "PATCH", path, member, map[string]any{"assignee": viewer})["incident"].(map[string]any)
	if inc["assignee"].(map[string]any)["id"] != viewer {
		t.Fatalf("reassigned: %v", inc)
	}
	inc = e.must(200, "PATCH", path, member, map[string]any{"assignee": ""})["incident"].(map[string]any)
	if inc["assignee"] != nil {
		t.Fatalf("unassigned: %v", inc)
	}

	// Another org cannot reach it.
	other := e.project()
	if code, _ := e.do("PATCH", other.api("/incidents/"+id), other.owner, map[string]any{"assignee": "me"}); code != 404 {
		t.Fatalf("other org: %d", code)
	}
}
