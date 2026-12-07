// SPDX-License-Identifier: AGPL-3.0-only

package security

import "strings"

// agent is a declared AI agent: a user agent token and its category.
type agent struct{ Token, Category string }

// agentCategories are the categories of aiAgents, in the order of the SDK's AGENT_CATEGORIES.
var agentCategories = []string{"training", "assistant", "search"}

// aiAgents is a copy of AI_AGENTS in packages/security-sdk/src/agents.ts (the source of truth; TestAgentsMatchSDK
// fails when they differ). Change both together.
var aiAgents = []agent{
	{"GPTBot", "training"},
	{"ClaudeBot", "training"},
	{"CCBot", "training"},
	{"Bytespider", "training"},
	{"Meta-ExternalAgent", "training"},
	{"Diffbot", "training"},
	{"ChatGPT-User", "assistant"},
	{"Claude-User", "assistant"},
	{"Perplexity-User", "assistant"},
	{"Meta-ExternalFetcher", "assistant"},
	{"MistralAI-User", "assistant"},
	{"DuckAssistBot", "assistant"},
	{"OAI-SearchBot", "search"},
	{"Claude-SearchBot", "search"},
	{"PerplexityBot", "search"},
	{"YouBot", "search"},
}

// agentOf returns the name and category of the declared AI agent in a user agent (case-insensitive substring,
// first match), or empty strings.
func agentOf(ua string) (name, category string) {
	lower := strings.ToLower(ua)
	for _, a := range aiAgents {
		if strings.Contains(lower, strings.ToLower(a.Token)) {
			return a.Token, a.Category
		}
	}
	return "", ""
}
