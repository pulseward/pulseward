// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestCheckIn(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	ctx := context.Background()
	o, _ := e.ten.Org(ctx, p.org)
	kp, _ := e.ten.Project(ctx, o, p.slug)
	check := func(in kernel.CheckIn) bool {
		t.Helper()
		found, err := e.mod.CheckIn(ctx, o, kp, in)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if check(kernel.CheckIn{Slug: "nightly-backup", Status: "ok"}) {
		t.Fatal("found a monitor that does not exist")
	}

	// An existing heartbeat monitor matches by its name as a slug.
	id := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Nightly Backup", "type": "heartbeat", "interval": 3600})["monitor"].(map[string]any)["id"].(string)
	if !check(kernel.CheckIn{Slug: "nightly-backup", Status: "in_progress"}) {
		t.Fatal("not matched")
	}
	ms := 1500
	check(kernel.CheckIn{Slug: "Nightly-Backup", Status: "ok", DurationMs: &ms})
	var last *int
	_ = e.pool.QueryRow(ctx, `SELECT last_response_ms FROM uptime.monitors WHERE id = $1`, id).Scan(&last)
	if s, _ := e.monitorStatus(id); s != "up" || last == nil || *last != 1500 {
		t.Fatalf("after ok: %s %v", s, last)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE uptime.monitors SET last_ping_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	check(kernel.CheckIn{Slug: "nightly-backup", Status: "error"})
	if s, open := e.monitorStatus(id); s != "down" || open != 1 {
		t.Fatalf("after error: %s open=%d", s, open)
	}
	var kinds string
	_ = e.pool.QueryRow(ctx, `SELECT string_agg(kind, ',' ORDER BY received_at) FROM uptime.pings WHERE monitor_id = $1`, id).Scan(&kinds)
	if kinds != "start,success,fail" {
		t.Fatalf("pings: %s", kinds)
	}

	// monitor_config creates a missing monitor once, with its schedule and margin as grace.
	job := &kernel.CronJob{Crontab: "0 3 * * *", Timezone: "Europe/Vienna", MarginMinutes: 5}
	if !check(kernel.CheckIn{Slug: "db-dump", Status: "ok", Schedule: job}) || !check(kernel.CheckIn{Slug: "db-dump", Status: "in_progress", Schedule: job}) {
		t.Fatal("not created")
	}
	var n, grace int
	var cron, tz string
	_ = e.pool.QueryRow(ctx, `SELECT count(*), max(config->>'cron'), max(config->>'timezone'), max((config->>'graceSeconds')::int)
		FROM uptime.monitors WHERE project_id = $1 AND name = 'db-dump' AND type = 'heartbeat'`, p.id).Scan(&n, &cron, &tz, &grace)
	if n != 1 || cron != "0 3 * * *" || tz != "Europe/Vienna" || grace != 300 {
		t.Fatalf("created: n=%d cron=%q tz=%q grace=%d", n, cron, tz, grace)
	}
	e.audit.mu.Lock()
	created := strings.Count(strings.Join(e.audit.actions, ","), "uptime.monitor.created")
	e.audit.mu.Unlock()
	if created != 2 { // Nightly Backup through the API, db-dump from the check-in
		t.Fatal("creation not audited")
	}
	if _, err := e.mod.CheckIn(ctx, o, kp, kernel.CheckIn{Slug: "bad", Status: "ok", Schedule: &kernel.CronJob{Crontab: "61 * * * *"}}); err == nil {
		t.Fatal("invalid crontab accepted")
	}

	// Another project's monitor of the same name is never touched.
	other := e.project()
	e.must(201, "POST", other.api("/monitors"), other.owner, map[string]any{"name": "shared", "type": "heartbeat", "interval": 3600})
	if check(kernel.CheckIn{Slug: "shared", Status: "ok"}) {
		t.Fatal("matched another project's monitor")
	}

	// Random slugs create at most checkInCreatesPerHour monitors per project and hour.
	created = 0
	for i := range checkInCreatesPerHour + 2 {
		if found, _ := e.mod.CheckIn(ctx, o, kp, kernel.CheckIn{Slug: fmt.Sprintf("job-%d", i), Status: "ok", Schedule: &kernel.CronJob{IntervalS: 3600}}); found {
			created++
		}
	}
	if created != checkInCreatesPerHour-1 { // db-dump took one
		t.Fatalf("created %d monitors from check-ins", created)
	}
}
