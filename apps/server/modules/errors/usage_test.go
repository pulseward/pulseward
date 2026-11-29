// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// fakeUsage refuses the orgs in over and records what is counted.
type fakeUsage struct {
	kernel.NopUsage
	mu       sync.Mutex
	over     map[string]bool
	recorded map[string]int64 // org/module/unit
	rules    []kernel.Retention
}

func (f *fakeUsage) Admit(org, _ string) (bool, time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.over[org] {
		return false, time.Hour
	}
	return true, 0
}

func (f *fakeUsage) Record(org, _, module, unit string, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recorded[org+"/"+module+"/"+unit] += n
}

func (f *fakeUsage) Retention(context.Context, string, int) ([]kernel.Retention, error) {
	return f.rules, nil
}

func TestQuotaExceeded(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web")
	key := e.ingestKey(o, "web")
	fu := &fakeUsage{over: map[string]bool{}, recorded: map[string]int64{}}
	e.m.deps.Usage = fu

	e.ingest(key, ev("TypeError", "counted", nil))
	if got := fu.recorded[o.id+"/errors/events"]; got != 1 {
		t.Fatalf("recorded %d, want 1", got)
	}

	fu.over[o.id] = true
	for _, path := range []string{envelopePath, "/ingest/errors/api/1/store/"} {
		event := ev("TypeError", "refused", nil)
		body := envelopeOf(event)
		if strings.Contains(path, "store") {
			body, _ = json.Marshal(event)
		}
		code, resp := e.raw("POST", path, key, "", body)
		if code != 429 || !strings.Contains(resp, "quota_exceeded") {
			t.Fatalf("%s: %d %s", path, code, resp)
		}
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE project_id = $1`, o.projects["web"]); n != 1 {
		t.Fatalf("stored %d events, want only the first", n)
	}
	if got := fu.recorded[o.id+"/errors/events"]; got != 1 {
		t.Fatalf("recorded %d after refusals, want 1", got)
	}
}

func TestOrgRetention(t *testing.T) {
	e := newAPIEnv(t)
	short, other := e.org("web"), e.org("web")
	old := time.Now().AddDate(0, 0, -10)
	var issues []string
	for _, o := range []apiOrg{short, other} {
		is := e.issue(o.projects["web"], 1, apiIssue{title: "Old", level: "error", status: "unresolved"})
		e.event(is, old, "", "", nil)
		e.exec(`UPDATE errors.events SET received_at = $2 WHERE issue_id = $1`, is, old)
		e.exec(`UPDATE errors.issues SET last_seen = $2 WHERE id = $1`, is, old)
		issues = append(issues, is)
	}
	fresh := e.issue(short.projects["web"], 2, apiIssue{title: "Fresh", level: "error", status: "unresolved"})
	e.event(fresh, time.Now(), "", "", nil)
	e.m.deps.Usage = &fakeUsage{rules: []kernel.Retention{{Days: 7, ProjectIDs: []string{short.projects["web"]}}}}

	if err := e.m.orgRetain(context.Background(), 90); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE issue_id = $1`, issues[0]); n != 0 {
		t.Fatalf("short org: %d old events left", n)
	}
	if n := e.count(`SELECT count(*) FROM errors.issues WHERE id = $1`, issues[0]); n != 0 {
		t.Fatal("short org: old issue left")
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE issue_id = $1`, issues[1]); n != 1 {
		t.Fatalf("other org lost its events (%d left)", n)
	}
	if n := e.count(`SELECT count(*) FROM errors.events WHERE issue_id = $1`, fresh); n != 1 {
		t.Fatal("short org lost a fresh event")
	}
}
