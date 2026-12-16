// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type inboxRec struct{ calls []kernel.Notification }

func (r *inboxRec) NotifyUsers(_ context.Context, _ *kernel.Org, users []string, category string, n kernel.Notification) error {
	if category == kernel.CategoryAssigned && len(users) == 1 {
		n.Fields = [][2]string{{"to", users[0]}}
		r.calls = append(r.calls, n)
	}
	return nil
}
func (*inboxRec) Mentioned(context.Context, kernel.Org, string) ([]string, error) { return nil, nil }

func TestIncidentAssignedNotification(t *testing.T) {
	e := newEnv(t)
	rec := &inboxRec{}
	e.mod.deps.UserNotify = rec
	p := e.project()
	mon := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"project": "web", "name": "Cron", "type": "heartbeat", "interval": 60})["monitor"].(map[string]any)
	var id string
	if err := e.pool.QueryRow(t.Context(), `INSERT INTO uptime.incidents (project_id, monitor_id, number, kind, cause, started_at)
		VALUES ($1, $2, 1, 'down', 'No heartbeat', now()) RETURNING id::text`, p.id, mon["id"]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	member := e.member(p, "member")
	path := p.api("/incidents/" + id)
	e.must(200, "PATCH", path, p.owner, map[string]any{"assignee": member})
	e.must(200, "PATCH", path, p.owner, map[string]any{"assignee": member}) // unchanged: no second one
	e.must(200, "PATCH", path, p.owner, map[string]any{"assignee": ""})
	if len(rec.calls) != 1 || rec.calls[0].Fields[0][1] != member || rec.calls[0].Event != "incident.assigned" ||
		rec.calls[0].Project == nil || rec.calls[0].Project.ID != p.id || rec.calls[0].Title != "WEB-INC-1 on Cron was assigned to you" {
		t.Fatalf("notifications: %+v", rec.calls)
	}
}
