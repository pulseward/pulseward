// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type fakeUsage struct {
	kernel.NopUsage
	mu     sync.Mutex
	limit  map[string]int64 // org ID -> monitors
	checks int64
	rules  []kernel.Retention
}

func (f *fakeUsage) Limit(_ context.Context, org, module string) (int64, bool, error) {
	n, ok := f.limit[org]
	return n, ok && module == "uptime", nil
}

func (f *fakeUsage) Record(_, _, module, unit string, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if module == "uptime" && unit == kernel.UnitChecks {
		f.checks += n
	}
}

func (f *fakeUsage) Retention(context.Context, string, int) ([]kernel.Retention, error) {
	return f.rules, nil
}

func (e *env) orgID(p proj) string {
	o, err := e.ten.Org(context.Background(), p.org)
	if err != nil {
		e.t.Fatal(err)
	}
	return o.ID
}

func TestMonitorQuotaGaugesAndChecks(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	fu := &fakeUsage{limit: map[string]int64{e.orgID(p): 2}}
	e.mod.deps.Usage = fu
	hb := func(name string) map[string]any {
		return map[string]any{"name": name, "type": "heartbeat", "interval": 3600}
	}

	first := e.must(201, "POST", p.api("/monitors"), p.owner, hb("one"))["monitor"].(map[string]any)
	e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "Group", "type": "group"}) // groups do not count
	// A dry run counts the monitors it accepted, so it answers like the import: one left.
	two := `{"format":"pulseward-uptime","version":1,"monitors":[{"name":"g","type":"group"},
		{"name":"a","type":"heartbeat","interval":3600,"timeout":5},{"name":"b","type":"heartbeat","interval":3600,"timeout":5}]}`
	dry := e.must(200, "POST", p.api("/monitors/import?dryRun=true"), p.owner, map[string]any{"project": "web", "data": json.RawMessage(two)})
	if dry["created"] != 2.0 || !strings.Contains(string(mustJSON(dry["skipped"])), "at most 2 monitors") {
		t.Fatalf("dry run over the limit: %v", dry)
	}
	e.must(201, "POST", p.api("/monitors"), p.owner, hb("two"))
	code, body := e.do("POST", p.api("/monitors"), p.owner, hb("three"))
	if code != 409 || !strings.Contains(string(body), "quota_exceeded") {
		t.Fatalf("over the limit: %d %s", code, body)
	}
	data := `{"format":"pulseward-uptime","version":1,"monitors":[{"name":"imp","type":"heartbeat","interval":3600,"timeout":5}]}`
	res := e.must(200, "POST", p.api("/monitors/import"), p.owner, map[string]any{"project": "web", "data": json.RawMessage(data)})
	if res["created"] != 0.0 || !strings.Contains(string(mustJSON(res["skipped"])), "at most 2 monitors") {
		t.Fatalf("import over the limit: %v", res)
	}
	e.must(201, "POST", other.api("/monitors"), other.owner, hb("unlimited org"))

	g, err := e.mod.Gauges(context.Background(), e.orgID(p))
	if err != nil || len(g) != 1 || g[p.id]["monitors"] != 2 {
		t.Fatalf("gauges = %v, %v", g, err)
	}

	e.must(200, "GET", first["pushPath"].(string), "", nil)
	if fu.checks != 1 {
		t.Fatalf("checks recorded = %d, want 1", fu.checks)
	}
}

func TestOrgRetention(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	short, other := e.project(), e.project()
	fu := &fakeUsage{}
	e.mod.deps.Usage = fu
	e.mod.housekeep(ctx) // creates the partitions
	old := time.Now().AddDate(0, 0, -5)
	var ids []string
	for _, p := range []proj{short, other} {
		id := e.must(201, "POST", p.api("/monitors"), p.owner, map[string]any{"name": "hb", "type": "heartbeat", "interval": 3600})["monitor"].(map[string]any)["id"].(string)
		for _, at := range []time.Time{old, time.Now()} {
			if _, err := e.pool.Exec(ctx, `INSERT INTO uptime.check_results (monitor_id, checked_at, status) VALUES ($1, $2, 1)`, id, at); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, id)
	}
	fu.rules = []kernel.Retention{{Days: 3, ProjectIDs: []string{short.id}}}
	e.mod.orgRetainAt = time.Time{}
	e.mod.housekeep(ctx)
	for i, want := range []int{1, 2} {
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM uptime.check_results WHERE monitor_id = $1`, ids[i]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("monitor %d keeps %d results, want %d", i, n, want)
		}
	}
}
