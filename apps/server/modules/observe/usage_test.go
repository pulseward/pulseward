// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type fakeUsage struct {
	kernel.NopUsage
	mu       sync.Mutex
	over     bool
	recorded map[string]int64 // module/unit
	rules    []kernel.Retention
}

func (f *fakeUsage) Admit(string, string) (bool, time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.over, time.Hour
}

func (f *fakeUsage) Record(_, _, module, unit string, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recorded[module+"/"+unit] += n
}

func (f *fakeUsage) Retention(context.Context, string, int) ([]kernel.Retention, error) {
	return f.rules, nil
}

func (e *env) count(sql string, a ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, a...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestQuotaExceeded(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	fu := &fakeUsage{recorded: map[string]int64{}}
	e.mod.deps.Usage = fu

	msg := logsOf("api", "prod", logRecord(time.Now(), 9, "counted", nil))
	raw, _ := proto.Marshal(msg)
	e.export("/v1/logs", key, msg)
	if got := fu.recorded["observe/logs"]; got != int64(len(raw)) {
		t.Fatalf("recorded %d bytes, want the uncompressed body's %d", got, len(raw))
	}

	fu.over = true
	auth := "Bearer " + key
	for _, c := range []struct{ path, ct, body string }{
		{"/v1/logs", "application/x-protobuf", string(raw)},
		{"/v1/logs", "application/json", `{"resourceLogs":[]}`},
		{"/v1/json", "application/json", `[{"message":"refused"}]`},
	} {
		code, hdr, b := e.do("POST", "/ingest/observe"+c.path, map[string]string{"Authorization": auth, "Content-Type": c.ct}, []byte(c.body))
		if code != 429 || hdr.Get("Retry-After") == "" || !strings.Contains(string(b), "quota_exceeded") {
			t.Fatalf("%s %s: %d %v %q", c.path, c.ct, code, hdr, b)
		}
	}
	if n := e.count(`SELECT count(*) FROM observe.logs WHERE project_id = $1`, p.id); n != 1 {
		t.Fatalf("stored %d logs, want only the first", n)
	}
}

func TestOrgRetention(t *testing.T) {
	e := newEnv(t)
	short, other := e.project(), e.project()
	old := time.Now().AddDate(0, 0, -5)
	for _, p := range []proj{short, other} {
		key := e.key(p, "observe")
		e.export("/v1/logs", key, logsOf("api", "prod", logRecord(old, 9, "old", nil)))
		e.export("/v1/logs", key, logsOf("api", "prod", logRecord(time.Now(), 9, "fresh", nil)))
		e.export("/v1/metrics", key, metricsOf("api", gaugeAt("g", old, 1), gaugeAt("g", time.Now(), 1)))
	}
	fu := &fakeUsage{rules: []kernel.Retention{{Days: 3, ProjectIDs: []string{short.id}}}}
	for _, x := range orgRows {
		s := partitions
		s.Tables = x.tables
		n, err := s.OrgRetention(context.Background(), e.mod.deps.Pool, fu, "observe", e.mod.retention.Get(), x.filter, time.Now())
		if err != nil || n != 1 {
			t.Fatalf("%v: deleted %d, %v; want 1", x.tables, n, err)
		}
	}
	for p, want := range map[string]int{short.id: 1, other.id: 2} {
		if got := e.count(`SELECT count(*) FROM observe.metric_points WHERE `+projectSeries+`$1)`, p); got != want {
			t.Fatalf("%d metric points left, want %d", got, want)
		}
	}
	if got := e.count(`SELECT count(*) FROM observe.logs WHERE project_id = $1`, short.id); got != 1 {
		t.Fatalf("short org keeps %d logs, want the fresh one", got)
	}
	if got := e.count(`SELECT count(*) FROM observe.logs WHERE project_id = $1`, other.id); got != 2 {
		t.Fatalf("other org keeps %d logs, want 2", got)
	}
}
