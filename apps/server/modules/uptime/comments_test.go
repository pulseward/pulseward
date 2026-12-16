// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type commentRec struct{ events []string }

func (r *commentRec) NotifyUsers(_ context.Context, _ *kernel.Org, users []string, _ string, n kernel.Notification) error {
	for _, u := range users {
		r.events = append(r.events, n.Event+":"+u)
	}
	return nil
}
func (*commentRec) Mentioned(context.Context, kernel.Org, string) ([]string, error) { return nil, nil }

func TestIncidentComments(t *testing.T) {
	e := newEnv(t)
	rec := &commentRec{}
	e.mod.deps.UserNotify = rec
	p, other := e.project(), e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "Cron", "type": "heartbeat", "interval": 60})["monitor"].(map[string]any)
	var id string
	if err := e.pool.QueryRow(t.Context(), `INSERT INTO uptime.incidents (project_id, monitor_id, number, kind, cause, started_at, assignee_id)
		VALUES ($1, $2, 1, 'down', 'No heartbeat', now(), $3) RETURNING id::text`, p.id, mon["id"], p.owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	viewer, member := e.member(p, "viewer"), e.member(p, "member")
	b := p.api("/incidents/" + id + "/comments")

	e.must(404, "POST", b, viewer, map[string]string{"body": "hi"})
	e.must(404, "GET", other.api("/incidents/"+id+"/comments"), other.owner, nil)
	c := e.must(201, "POST", b, member, map[string]string{"body": "Restarted the *worker*.\nWatching it."})["comment"].(map[string]any)
	if len(rec.events) != 1 || rec.events[0] != "incident.comment:"+p.owner {
		t.Fatalf("notifications %v", rec.events)
	}
	if l := e.must(200, "GET", b, viewer, nil)["comments"].([]any); len(l) != 1 || l[0].(map[string]any)["body"] != "Restarted the *worker*.\nWatching it." {
		t.Fatalf("list %v", l)
	}
	e.must(404, "PATCH", b+"/"+c["id"].(string), p.owner, map[string]string{"body": "x"})
	e.must(204, "DELETE", b+"/"+c["id"].(string), p.owner, nil)
	if e.audit.last.Action != "uptime.comment.deleted" || e.audit.last.TargetID != c["id"] {
		t.Fatalf("audit %+v", e.audit.last)
	}
}
