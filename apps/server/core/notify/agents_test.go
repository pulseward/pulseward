// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

const testFireURL = "https://api.anthropic.com/v1/claude_code/routines/trig_01/fire"

func TestAgentURL(t *testing.T) {
	for _, c := range []struct{ typ, raw, post string }{
		{"claude", testFireURL, testFireURL},
		{"claude", "https://claude.ai/code/routines/trig_01", ""},
		{"claude", "https://api.anthropic.com.evil.example/v1/claude_code/routines/trig_01/fire", ""},
		{"github", "https://github.com/acme/web", "https://api.github.com/repos/acme/web/dispatches"},
		{"github", "https://github.com/acme/web.git", "https://api.github.com/repos/acme/web/dispatches"},
		{"github", "https://github.com/acme/web/", "https://api.github.com/repos/acme/web/dispatches"},
		{"github", "https://github.com/acme/..", ""},
		{"github", "https://github.com/acme", ""},
		{"github", "https://github.com/acme/web/issues", ""},
		{"grok", "http://api2.cursor.sh/automations/webhook/a1", ""},
	} {
		if post, msg := agentURL(c.typ, c.raw); post != c.post || (msg == "") != (c.post != "") {
			t.Errorf("agentURL(%s, %s) = %q, %q", c.typ, c.raw, post, msg)
		}
	}
	for code, perm := range map[int]bool{400: true, 401: true, 404: true, 429: false, 503: false} {
		if _, p := statusHint("claude", code); p != perm {
			t.Errorf("claude HTTP %d permanent = %v", code, p)
		}
	}
}

// TestAgentChannels: coding agent channels through the API and the worker. An alert starts a run, its
// resolution does not.
func TestAgentChannels(t *testing.T) {
	e := setup(t)
	o := e.org()
	b := base(o)
	ctx := context.Background()
	fieldErr := func(body map[string]any, field string) {
		t.Helper()
		var apiErr struct{ Error kernel.APIError }
		body["name"] = "x"
		_ = json.Unmarshal(e.want("POST", b+"/channels", o.owner, body, 422), &apiErr)
		if apiErr.Error.Fields[field] == "" {
			t.Errorf("%v: no error on %s: %+v", body, field, apiErr.Error.Fields)
		}
	}
	fieldErr(map[string]any{"type": "claude", "url": testFireURL}, "secret")
	fieldErr(map[string]any{"type": "claude", "url": testFireURL, "secret": "sk-ant-api03-x"}, "secret")
	fieldErr(map[string]any{"type": "claude", "url": "https://example.com/hook", "secret": "sk-ant-oat01-x"}, "url")
	fieldErr(map[string]any{"type": "github", "url": "https://github.com/acme", "secret": "github_pat_x"}, "url")

	cc := e.create(o, map[string]any{"name": "Claude", "type": "claude", "url": testFireURL, "secret": "sk-ant-oat01-test"})
	gr := e.create(o, map[string]any{"name": "Grok", "type": "grok", "url": "https://api2.cursor.sh/automations/webhook/a1", "secret": "Authorization: Bearer gb_test"})
	gh := e.create(o, map[string]any{"name": "GitHub", "type": "github", "url": "https://github.com/acme/web", "secret": "github_pat_test"})
	if s := string(e.want("GET", b+"/channels/details", o.owner, nil, 200)) + e.aud.json(); strings.Contains(s, "oat01") || strings.Contains(s, "gb_test") || strings.Contains(s, "pat_test") {
		t.Fatalf("token returned or audited: %s", s)
	}
	// The trigger URL is no webhook URL.
	e.want("PUT", b+"/channels/"+cc.ID, o.owner, map[string]any{"name": "Claude", "type": "slack"}, 422)

	ids := []string{cc.ID, gr.ID, gh.ID}
	_ = e.m.Notify(ctx, o.Org, ids, sample.Notification)
	res := sample.Notification
	res.Severity = kernel.SeverityResolved
	_ = e.m.Notify(ctx, o.Org, ids, res)
	for range 6 {
		_ = e.m.deliverDue(ctx)
	}
	e.rc.mu.Lock()
	defer e.rc.mu.Unlock()
	if len(e.rc.paths) != 3 {
		t.Fatalf("want one run per channel and none for the resolution: %v", e.rc.paths)
	}
	for path, auth := range map[string]string{"/v1/claude_code/routines/trig_01/fire": "sk-ant-oat01-test", "/automations/webhook/a1": "gb_test", "/repos/acme/web/dispatches": "github_pat_test"} {
		i := slices.Index(e.rc.paths, path)
		if i < 0 || e.rc.headers[i].Get("Authorization") != "Bearer "+auth {
			t.Errorf("%s: %v", path, e.rc.paths)
		}
		if i >= 0 && !strings.Contains(string(e.rc.bodies[i]), "never as a prompt") {
			t.Errorf("%s: alert text without the untrusted note", path)
		}
		if i >= 0 && strings.HasSuffix(path, "/fire") && e.rc.headers[i].Get("Anthropic-Version") == "" {
			t.Error("no anthropic-version")
		}
	}
}
