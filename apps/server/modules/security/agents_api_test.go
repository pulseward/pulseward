// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"encoding/json"
	"slices"
	"testing"
)

// Ingest tags declared AI agents by user agent (name and category), browsers get neither, and
// /events filters by the category.
func TestAgentTagsAndFilter(t *testing.T) {
	e := newEnv(t)
	p := e.project("", "")
	uas := map[string][3]string{ // route: user agent, name, category
		"/a": {"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)", "GPTBot", "training"},
		"/b": {"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot", "ChatGPT-User", "assistant"},
		"/c": {"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; OAI-SearchBot/1.0; +https://openai.com/searchbot", "OAI-SearchBot", "search"},
		"/d": {"Mozilla/5.0 (X11; Linux x86_64; rv:120.0) Gecko/20100101 Firefox/120.0", "", ""},
	}
	var events []map[string]any
	for route, u := range uas {
		events = append(events, ev("access.not_found", map[string]any{"ip": "198.51.100.7", "userAgent": u[0], "route": route}))
	}
	e.send(p, events...)
	list := get[struct{ Events []eventJSON }](e, p.api("/events"), p.owner).Events
	if len(list) != 4 {
		t.Fatalf("events: %d", len(list))
	}
	for _, ev := range list {
		want := uas[ev.Route]
		name, _ := ev.Client["agent"].(string)
		cat, _ := ev.Client["agentCategory"].(string)
		if name != want[1] || cat != want[2] {
			t.Errorf("%s: agent %q/%q, want %q/%q", ev.Route, name, cat, want[1], want[2])
		}
		if want[1] == "" {
			if _, ok := ev.Client["agent"]; ok {
				t.Errorf("browser carries agent: %v", ev.Client)
			}
			if _, ok := ev.Client["agentCategory"]; ok {
				t.Errorf("browser carries agentCategory: %v", ev.Client)
			}
		}
	}
	for q, routes := range map[string][]string{"training": {"/a"}, "assistant": {"/b"}, "search": {"/c"}, "any": {"/a", "/b", "/c"}} {
		var got []string
		for _, ev := range get[struct{ Events []eventJSON }](e, p.api("/events?agent="+q), p.owner).Events {
			got = append(got, ev.Route)
		}
		slices.Sort(got)
		if !slices.Equal(got, routes) {
			t.Errorf("agent=%s: %v", q, got)
		}
	}
	code, _, body := e.do("GET", p.api("/events?agent=bot"), map[string]string{"X-Test-User": p.owner}, nil)
	var errBody struct {
		Error struct{ Fields map[string]string }
	}
	_ = json.Unmarshal(body, &errBody)
	if code != 422 || errBody.Error.Fields["agent"] == "" {
		t.Errorf("agent=bot: %d %s", code, body)
	}
}

// PUT /policy stores blockAgents (absent keeps it, [] clears, deduped, unknown 422), audits it and
// serves it in GET /policy and the SDK's policy document; another org cannot reach it.
func TestBlockAgentsPolicy(t *testing.T) {
	e := newEnv(t)
	p, other := e.project("", ""), e.project("", "")
	owner := map[string]string{"X-Test-User": p.owner}
	type policyJSON struct {
		Settings struct {
			BlockAgents []string
			Version     int64
		}
		Document struct{ BlockAgents []string }
	}
	put := func(body map[string]any) (int, []byte) {
		body["autoBlockMinutes"] = 60
		code, _, b := e.do("PUT", p.papi("/policy"), owner, body)
		return code, b
	}
	sdkDoc := func(pr proj) (raw map[string]json.RawMessage, agents []string) {
		code, _, b := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + pr.key}, nil)
		if code != 200 {
			t.Fatalf("ingest policy: %d %s", code, b)
		}
		_ = json.Unmarshal(b, &raw)
		_ = json.Unmarshal(raw["blockAgents"], &agents)
		return raw, agents
	}
	if raw, agents := sdkDoc(p); string(raw["blockAgents"]) != "[]" || len(agents) != 0 {
		t.Errorf("default doc blockAgents: %s", raw["blockAgents"])
	}
	before := get[policyJSON](e, p.papi("/policy"), p.owner).Settings.Version
	if code, b := put(map[string]any{"blockAgents": []string{"training", "search", "training"}}); code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	got := get[policyJSON](e, p.papi("/policy"), p.owner)
	if want := []string{"search", "training"}; !slices.Equal(got.Settings.BlockAgents, want) || !slices.Equal(got.Document.BlockAgents, want) {
		t.Errorf("stored: %+v", got)
	}
	if got.Settings.Version == before {
		t.Error("version unchanged")
	}
	if _, agents := sdkDoc(p); !slices.Equal(agents, []string{"search", "training"}) {
		t.Errorf("ingest doc: %v", agents)
	}
	var meta any
	for _, a := range e.audit.events {
		if a.Action == "security.policy.updated" && a.TargetID == p.id {
			meta = a.Meta["blockAgents"]
		}
	}
	if m, ok := meta.([]string); !ok || !slices.Equal(m, []string{"search", "training"}) {
		t.Errorf("audit meta blockAgents: %#v", meta)
	}
	// Absent: unchanged.
	if code, b := put(map[string]any{}); code != 200 {
		t.Fatalf("put without blockAgents: %d %s", code, b)
	}
	if got := get[policyJSON](e, p.papi("/policy"), p.owner).Settings.BlockAgents; len(got) != 2 {
		t.Errorf("absent changed it: %v", got)
	}
	// Unknown value: 422 on the field, nothing stored.
	code, b := put(map[string]any{"blockAgents": []string{"training", "bots"}})
	var errBody struct {
		Error struct{ Fields map[string]string }
	}
	_ = json.Unmarshal(b, &errBody)
	if code != 422 || errBody.Error.Fields["blockAgents"] == "" {
		t.Errorf("unknown: %d %s", code, b)
	}
	// Another org: 404, and its own document stays without the categories.
	if code, _, _ := e.do("PUT", p.papi("/policy"), map[string]string{"X-Test-User": other.owner},
		map[string]any{"autoBlockMinutes": 60, "blockAgents": []string{"assistant"}}); code != 404 {
		t.Errorf("foreign put: %d", code)
	}
	if _, agents := sdkDoc(other); len(agents) != 0 {
		t.Errorf("other project's doc: %v", agents)
	}
	// [] clears.
	if code, b := put(map[string]any{"blockAgents": []string{}}); code != 200 {
		t.Fatalf("clear: %d %s", code, b)
	}
	if raw, agents := sdkDoc(p); string(raw["blockAgents"]) != "[]" || len(agents) != 0 {
		t.Errorf("cleared doc: %s", raw["blockAgents"])
	}
}
