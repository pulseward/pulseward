// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"strings"
	"testing"
)

// Rules merge and split what the default grouping (or the SDK's fingerprint) does, for new events
// of their project only.
func TestGroupingRules(t *testing.T) {
	a := newAlertEnv(t)
	base := "/api/v1/orgs/" + a.o.slug + "/projects/"
	path := base + "web/errors/grouping"
	issues := func() int64 {
		t.Helper()
		return a.raw(t, `SELECT count(*) FROM errors.issues WHERE project_id = $1`)
	}
	reset := func() { a.exec(`DELETE FROM errors.issues WHERE project_id = $1`, a.webID) }
	save := func(rules ...any) {
		t.Helper()
		a.want("PUT", path, a.o.owner, map[string]any{"rules": rules}, 200)
	}
	rule := func(attribute, pattern string, fingerprint ...string) map[string]any {
		return map[string]any{"attribute": attribute, "pattern": pattern, "fingerprint": fingerprint}
	}
	send := func(typ, value, transaction string, fp ...any) {
		t.Helper()
		more := map[string]any{"transaction": transaction}
		if fp != nil {
			more["fingerprint"] = fp
		}
		a.ingest(a.key, ev(typ, value, more))
	}
	timeouts := func() {
		send("DbTimeout", "db 17 timed out", "/a")
		send("HttpTimeout", "upstream timed out", "/b", "sdk")
	}

	if b := string(a.want("GET", path, a.o.owner, nil, 200)); !strings.Contains(b, `"rules":[]`) {
		t.Fatalf("defaults %s", b)
	}
	timeouts()
	if n := issues(); n != 2 {
		t.Fatalf("without rules: %d issues", n)
	}

	// Merge: one literal fingerprint, also over the SDK's; the first match wins.
	reset()
	save(rule("message", "*TIMED out*", "timeouts"), rule("type", "Db*", "never"))
	timeouts()
	if n := issues(); n != 1 {
		t.Errorf("merged: %d issues, want 1", n)
	}
	send("Other", "boom", "/a")
	if n := issues(); n != 2 {
		t.Errorf("unmatched: %d issues, want 2", n)
	}

	// Split: the same error per transaction; {{ message }} ignores the numbers in it.
	reset()
	save(rule("type", "ApiError", "{{ default }}", "{{transaction}}"), rule("transaction", "/jobs/*", "{{ message }}"))
	send("ApiError", "x", "/a")
	send("ApiError", "x", "/a")
	send("ApiError", "x", "/b")
	if n := issues(); n != 2 {
		t.Errorf("split: %d issues, want 2", n)
	}
	send("JobError", "job 12 failed", "/jobs/1")
	send("JobError", "job 99 failed", "/jobs/2")
	send("JobError", "disk full", "/jobs/2")
	if n := issues(); n != 4 {
		t.Errorf("by message: %d issues, want 4", n)
	}

	for field, r := range map[string]map[string]any{
		"rules.0.attribute":   rule("level", "x", "y"),
		"rules.0.pattern":     rule("type", " ", "y"),
		"rules.0.fingerprint": rule("type", "x", " "),
	} {
		if b := string(a.want("PUT", path, a.o.owner, map[string]any{"rules": []any{r}}, 422)); !strings.Contains(b, field) {
			t.Errorf("%s: %s", field, b)
		}
	}
	if b := string(a.want("PUT", path, a.o.owner, map[string]any{"rules": []any{rule("type", "x", "{{ user }}")}}, 422)); !strings.Contains(b, "unknown variable") {
		t.Errorf("unknown variable: %s", b)
	}
	var got struct{ Rules []GroupingRule }
	if err := json.Unmarshal(a.want("GET", path, a.o.owner, nil, 200), &got); err != nil || len(got.Rules) != 2 || got.Rules[1].Pattern != "/jobs/*" {
		t.Errorf("stored %+v %v", got, err)
	}
	if !strings.Contains(a.aud.json(), "errors.grouping.updated") {
		t.Error("not audited")
	}

	viewer := a.member(a.o, "viewer")
	a.want("GET", path, viewer, nil, 404)
	a.want("PUT", path, viewer, map[string]any{"rules": []any{}}, 404)
	a.want("PUT", path, a.org("web").owner, map[string]any{"rules": []any{}}, 404)
}
