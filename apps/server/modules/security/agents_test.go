// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestAgentsMatchSDK keeps the Go list equal to the SDK's agents.ts (the source of truth).
func TestAgentsMatchSDK(t *testing.T) {
	b, err := os.ReadFile("../../../../packages/security-sdk/src/agents.ts")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	var got []agent
	for _, m := range regexp.MustCompile(`\{ token: "([^"]+)", category: "([^"]+)" \}`).FindAllStringSubmatch(src, -1) {
		got = append(got, agent{m[1], m[2]})
	}
	if len(got) == 0 || !reflect.DeepEqual(got, aiAgents) {
		t.Errorf("agents.go differs from agents.ts: update both together\nts: %v\ngo: %v", got, aiAgents)
	}
	m := regexp.MustCompile(`AGENT_CATEGORIES = \[([^\]]*)\]`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("AGENT_CATEGORIES not found in agents.ts")
	}
	var cats []string
	for _, c := range strings.Split(m[1], ",") {
		if c = strings.Trim(strings.TrimSpace(c), `"`); c != "" {
			cats = append(cats, c)
		}
	}
	if !reflect.DeepEqual(cats, agentCategories) {
		t.Errorf("agentCategories %v, agents.ts %v", agentCategories, cats)
	}
}

func TestAgentOf(t *testing.T) {
	const chrome = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	for ua, want := range map[string]agent{
		"Mozilla/5.0 AppleWebKit/537.36; compatible; GPTBot/1.2; +https://openai.com/gptbot":    {"GPTBot", "training"},
		"Mozilla/5.0 AppleWebKit/537.36; compatible; ChatGPT-User/1.0; +https://openai.com/bot": {"ChatGPT-User", "assistant"},
		"Mozilla/5.0; compatible; OAI-SearchBot/1.0; +https://openai.com/searchbot":             {"OAI-SearchBot", "search"},
		"claudebot/1.0": {"ClaudeBot", "training"},
		chrome:          {},
		"":              {},
	} {
		name, cat := agentOf(ua)
		if name != want.Token || cat != want.Category {
			t.Errorf("agentOf(%q) = %q, %q; want %q, %q", ua, name, cat, want.Token, want.Category)
		}
	}
	for _, a := range aiAgents {
		if !slices.Contains(agentCategories, a.Category) {
			t.Errorf("%s: unknown category %q", a.Token, a.Category)
		}
		for _, b := range aiAgents {
			if a != b && strings.Contains(strings.ToLower(b.Token), strings.ToLower(a.Token)) {
				t.Errorf("token %q is inside %q", a.Token, b.Token)
			}
		}
	}
}
