// SPDX-License-Identifier: MIT

/**
 * Declared AI agents recognised by user agent. This file is the source of truth: the server's
 * `modules/security/agents.go` is a copy and its test fails when the two differ, so change both together.
 *
 * Only tokens that appear in real user agents (not robots.txt-only tokens such as Google-Extended), and no token
 * may be part of another one. `training` = crawlers collecting data for model training, `assistant` = fetches a user
 * asked an AI assistant for, `search` = crawlers feeding an AI search index. One entry per line, in match order.
 */
export type AgentCategory = "training" | "assistant" | "search";

export const AGENT_CATEGORIES = ["training", "assistant", "search"] as const;

export const AI_AGENTS: readonly { token: string; category: AgentCategory }[] = [
  { token: "GPTBot", category: "training" },
  { token: "ClaudeBot", category: "training" },
  { token: "CCBot", category: "training" },
  { token: "Bytespider", category: "training" },
  { token: "Meta-ExternalAgent", category: "training" },
  { token: "Diffbot", category: "training" },
  { token: "ChatGPT-User", category: "assistant" },
  { token: "Claude-User", category: "assistant" },
  { token: "Perplexity-User", category: "assistant" },
  { token: "Meta-ExternalFetcher", category: "assistant" },
  { token: "MistralAI-User", category: "assistant" },
  { token: "DuckAssistBot", category: "assistant" },
  { token: "OAI-SearchBot", category: "search" },
  { token: "Claude-SearchBot", category: "search" },
  { token: "PerplexityBot", category: "search" },
  { token: "YouBot", category: "search" },
];

/** The declared AI agent behind a user agent (case-insensitive substring, first match), or undefined. */
export function agentOf(ua: string): { name: string; category: AgentCategory } | undefined {
  const lower = ua.toLowerCase();
  const a = AI_AGENTS.find((x) => lower.includes(x.token.toLowerCase()));
  return a && { name: a.token, category: a.category };
}
