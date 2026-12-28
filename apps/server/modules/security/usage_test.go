// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

type fakeUsage struct {
	kernel.NopUsage
	mu       sync.Mutex
	over     bool
	recorded int64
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
	if module == "security" && unit == kernel.UnitEvents {
		f.recorded += n
	}
}

func (f *fakeUsage) Retention(context.Context, string, int) ([]kernel.Retention, error) {
	return f.rules, nil
}

func (e *env) countEvents(projectID string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM security.events WHERE project_id = $1`, projectID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestQuotaExceeded(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	fu := &fakeUsage{}
	e.mod.deps.Usage = fu

	dup := ev("auth.login.succeeded", nil)
	e.send(p, dup, ev("auth.login.succeeded", nil))
	e.send(p, dup) // a resend is not counted twice
	if fu.recorded != 2 {
		t.Fatalf("recorded %d, want 2", fu.recorded)
	}
	fu.over = true
	code, hdr, body := e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + p.key},
		map[string]any{"events": []any{ev("auth.login.succeeded", nil)}})
	if code != 429 || hdr.Get("Retry-After") == "" || !strings.Contains(string(body), "quota_exceeded") {
		t.Fatalf("over quota: %d %v %s", code, hdr, body)
	}
	if n := e.countEvents(p.id); n != 2 {
		t.Fatalf("stored %d events, want 2", n)
	}
	// Refused before the body is read (too many events would be a 413) and before the SDK version is written.
	code, _, body = e.do("POST", "/ingest/security/v1/events", map[string]string{"Authorization": "Bearer " + p.key, sdkHeader: "@pulseward/security/0.3.1"},
		map[string]any{"events": make([]any, maxEvents+1)})
	if code != 429 {
		t.Fatalf("over quota with an oversized batch: %d %s", code, body)
	}
	var versions int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM security.sdk_versions WHERE project_id = $1`, p.id).Scan(&versions); err != nil || versions != 0 {
		t.Fatalf("recorded %d SDK versions, %v; want 0", versions, err)
	}
}

func TestOrgRetention(t *testing.T) {
	e := newEnv(t)
	short, other := e.project("", ""), e.project("", "")
	old := time.Now().UTC().AddDate(0, 0, -5).Format(time.RFC3339Nano)
	for _, p := range []proj{short, other} {
		e.send(p, ev("auth.login.succeeded", map[string]any{"timestamp": old}), ev("auth.login.succeeded", nil))
	}
	fu := &fakeUsage{rules: []kernel.Retention{{Days: 3, ProjectIDs: []string{short.id}}}}
	n, err := partitions.OrgRetention(context.Background(), e.pool, fu, "security", e.mod.retention.Get(), "project_id = ANY($1::uuid[])", time.Now())
	if err != nil || n != 1 {
		t.Fatalf("deleted %d, %v; want 1", n, err)
	}
	if got := e.countEvents(short.id); got != 1 {
		t.Fatalf("short org keeps %d events, want the fresh one", got)
	}
	if got := e.countEvents(other.id); got != 2 {
		t.Fatalf("other org keeps %d events, want 2", got)
	}
}
