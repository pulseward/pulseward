// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"strings"
	"testing"
)

func TestIncidentAssignee(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "Cron", "type": "heartbeat", "interval": 60})["monitor"].(map[string]any)
	var id string
	if err := e.pool.QueryRow(t.Context(), `INSERT INTO uptime.incidents (project_id, monitor_id, number, kind, cause, started_at)
		VALUES ($1, $2, 1, 'down', 'No heartbeat', now()) RETURNING id::text`, p.id, mon["id"]).Scan(&id); err != nil {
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

	// The short ID addresses it like the UUID.
	if got := e.must(200, "GET", p.api("/incidents/web-inc-1"), p.owner, nil)["incident"].(map[string]any); got["id"] != id || got["shortId"] != "WEB-INC-1" {
		t.Fatalf("by short ID: %v", got)
	}

	// Another org cannot reach it, also not by the short ID (its project has the same slug).
	other := e.project()
	if code, _ := e.do("PATCH", other.api("/incidents/"+id), other.owner, map[string]any{"assignee": "me"}); code != 404 {
		t.Fatalf("other org: %d", code)
	}
	if code, _ := e.do("GET", other.api("/incidents/WEB-INC-1"), other.owner, nil); code != 404 {
		t.Fatalf("other org by short ID: %d", code)
	}
}

func TestIncidentAcknowledge(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	e.must(200, "PUT", p.projectAPI("/alerts"), p.owner, map[string]any{"channelIds": []string{"c1"}, "onRecovery": true, "remindMinutes": 5})
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "Cron", "type": "heartbeat", "interval": 60})["monitor"].(map[string]any)
	var id string
	if err := e.pool.QueryRow(t.Context(), `INSERT INTO uptime.incidents (project_id, monitor_id, number, kind, cause, started_at, notified_at, last_notified_at)
		VALUES ($1, $2, 1, 'down', 'No heartbeat', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour') RETURNING id::text`,
		p.id, mon["id"]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := p.api("/incidents/" + id)
	reminders := func() int {
		var n int
		_ = e.pool.QueryRow(t.Context(), `SELECT reminders FROM uptime.incidents WHERE id = $1`, id).Scan(&n)
		return n
	}

	// A viewer may not acknowledge; a member may. The first acknowledger stays.
	viewer, member := e.member(p, "viewer"), e.member(p, "member")
	if code, _ := e.do("PATCH", path, viewer, map[string]any{"acknowledged": true}); code != 404 {
		t.Fatalf("viewer ack: %d", code)
	}
	inc := e.must(200, "PATCH", path, member, map[string]any{"acknowledged": true})["incident"].(map[string]any)
	if by, _ := inc["acknowledgedBy"].(map[string]any); inc["acknowledgedAt"] == nil || by == nil || by["id"] != member {
		t.Fatalf("acknowledged: %v", inc)
	}
	inc = e.must(200, "PATCH", path, p.owner, map[string]any{"acknowledged": true})["incident"].(map[string]any)
	if inc["acknowledgedBy"].(map[string]any)["id"] != member || inc["assignee"] != nil {
		t.Fatalf("re-acknowledged: %v", inc)
	}
	if l := e.must(200, "GET", p.api("/incidents?status=open&ack=false"), p.owner, nil)["incidents"].([]any); len(l) != 0 {
		t.Fatalf("ack=false: %v", l)
	}
	if l := e.must(200, "GET", p.api("/incidents?ack=true"), p.owner, nil)["incidents"].([]any); len(l) != 1 {
		t.Fatalf("ack=true: %v", l)
	}
	if code, _ := e.do("GET", p.api("/incidents?ack=maybe"), p.owner, nil); code != 422 {
		t.Fatalf("ack=maybe: %d", code)
	}
	tl := e.must(200, "GET", path, p.owner, nil)["timeline"].([]any)
	found := false
	for _, x := range tl {
		found = found || x.(map[string]any)["type"] == "acknowledged"
	}
	if !found {
		t.Fatalf("timeline: %v", tl)
	}

	// Acknowledged: no reminders. Unacknowledged: they resume.
	e.mod.housekeep(t.Context())
	if n := reminders(); n != 0 {
		t.Fatalf("reminded while acknowledged: %d", n)
	}
	inc = e.must(200, "PATCH", path, member, map[string]any{"acknowledged": false})["incident"].(map[string]any)
	if inc["acknowledgedAt"] != nil || inc["acknowledgedBy"] != nil {
		t.Fatalf("unacknowledged: %v", inc)
	}
	e.mod.housekeep(t.Context())
	if n := reminders(); n != 1 {
		t.Fatalf("reminders after unacknowledging: %d", n)
	}

	// Both fields in one request; an invalid assignee changes nothing.
	if code, _ := e.do("PATCH", path, member, map[string]any{"acknowledged": true, "assignee": e.user()}); code != 422 {
		t.Fatalf("invalid assignee: %d", code)
	}
	if e.must(200, "GET", path, p.owner, nil)["incident"].(map[string]any)["acknowledgedAt"] != nil {
		t.Fatal("acknowledged despite the 422")
	}
	inc = e.must(200, "PATCH", path, member, map[string]any{"acknowledged": true, "assignee": "me"})["incident"].(map[string]any)
	if inc["acknowledgedAt"] == nil || inc["assignee"].(map[string]any)["id"] != member {
		t.Fatalf("both: %v", inc)
	}
	if code, _ := e.do("PATCH", path, member, map[string]any{}); code != 422 {
		t.Fatalf("empty body: %d", code)
	}

	// Resolved incidents cannot be acknowledged or unacknowledged; another org cannot reach it.
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.incidents SET resolved_at = now(), acknowledged_at = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if code, body := e.do("PATCH", path, member, map[string]any{"acknowledged": true}); code != 422 {
		t.Fatalf("resolved ack: %d %s", code, body)
	}
	if code, _ := e.do("PATCH", path, member, map[string]any{"acknowledged": false}); code != 422 {
		t.Fatalf("resolved unack: %d", code)
	}
	if code, body := e.do("PATCH", path, member, map[string]any{"assignee": "me"}); code != 422 || !strings.Contains(string(body), `"assignee"`) {
		t.Fatalf("resolved assign: %d %s", code, body)
	}
	other := e.project()
	if code, _ := e.do("PATCH", other.api("/incidents/"+id), other.owner, map[string]any{"acknowledged": true}); code != 404 {
		t.Fatalf("other org: %d", code)
	}
}
