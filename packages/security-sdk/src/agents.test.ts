// SPDX-License-Identifier: MIT

import { expect, it } from "vitest";
import { AGENT_CATEGORIES, AI_AGENTS, agentOf } from "./agents.js";

const CHROME =
  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36";

it("recognises one agent per category", () => {
  expect(agentOf("Mozilla/5.0 AppleWebKit/537.36; compatible; GPTBot/1.2; +https://openai.com/gptbot")).toEqual({
    name: "GPTBot",
    category: "training",
  });
  expect(agentOf("Mozilla/5.0 AppleWebKit/537.36; compatible; ChatGPT-User/1.0; +https://openai.com/bot")).toEqual({
    name: "ChatGPT-User",
    category: "assistant",
  });
  expect(agentOf("Mozilla/5.0; compatible; OAI-SearchBot/1.0; +https://openai.com/searchbot")).toEqual({
    name: "OAI-SearchBot",
    category: "search",
  });
});

it("matches case-insensitively and ignores browsers", () => {
  expect(agentOf("claudebot/1.0")?.name).toBe("ClaudeBot");
  expect(agentOf(CHROME)).toBeUndefined();
  expect(agentOf("")).toBeUndefined();
});

it("lists only known categories, and no token inside another's", () => {
  expect(AGENT_CATEGORIES).toEqual(["training", "assistant", "search"]);
  for (const a of AI_AGENTS) {
    expect(AGENT_CATEGORIES).toContain(a.category);
    for (const b of AI_AGENTS) {
      if (a !== b) expect(b.token.toLowerCase()).not.toContain(a.token.toLowerCase());
    }
  }
});
