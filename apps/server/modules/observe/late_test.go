// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

// An error logged just before an evaluation and exported just after it still counts.
func TestAlertCountsLateLogs(t *testing.T) {
	e := newEnv(t)
	n := &notes{}
	e.mod.deps.Notify = n
	p := e.project()
	key := e.key(p, "observe")
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE observe.alert_rules SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"name": "err", "enabled": true, "signal": "logs", "filters": "severity=error", "op": ">=", "threshold": 1, "windowMinutes": 1, "channels": []string{"c1"}})
	if code, _, out := e.do("POST", "/api/v1/orgs/"+p.org+"/projects/"+p.slug+"/observe/alerts", map[string]string{"X-Test-User": p.owner, "Content-Type": "application/json"}, b); code != 201 {
		t.Fatal(code, string(out))
	}
	now := time.Now()
	if err := e.mod.evaluateDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	e.export("/v1/logs", key, logsOf("api", "prod", logRecord(now.Add(-3*time.Second), 17, "boom", nil)))
	if err := e.mod.evaluateDue(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := n.take(); len(got) != 1 {
		t.Errorf("%d notifications", len(got))
	}
}

func TestNestedECSFields(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	b, _ := decodeBulk(httptest.NewRequest("POST", "/es/_bulk", nil), []byte(`{"create":{"_index":"x"}}`+"\n"+`{"@timestamp":"`+now.UTC().Format(time.RFC3339)+
		`","message":"m","log":{"level":"error"},"service":{"name":"api"}}`+"\n"), e.mod.window(now), nil)
	if row := b.rows[0]; row[2] != severityFromText("error") || row[8] != "api" {
		t.Errorf("severity %v, service %v", row[2], row[8])
	}
}
