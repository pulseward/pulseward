// SPDX-License-Identifier: MIT

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSecurity, normalizePolicy } from "./client.js";
import { denial, fieldsOf, middlewareFlow } from "./http.js";
import type { WireEvent } from "./types.js";

const GPTBOT = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)";
const CHATGPT_USER = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot";

/** A client whose platform policy blocks AI training crawlers; records the events it sends. */
async function setup(action: "monitor" | "block", extra: Record<string, unknown> = {}) {
  const got: WireEvent[] = [];
  const fetch = (async (url: string | URL | Request, init: RequestInit = {}) => {
    if (String(url).endsWith("/v1/policy")) return new Response(JSON.stringify({ version: 1, [action === "block" ? "blockAgents" : "monitorAgents"]: ["training"], ...extra }));
    got.push(...(JSON.parse(String(init.body)) as { events: WireEvent[] }).events);
    return new Response(JSON.stringify({ accepted: 1, duplicates: 0, rejected: [] }));
  }) as typeof globalThis.fetch;
  const s = createSecurity({ endpoint: "https://pw.test/ingest/security", key: "k", fetch, logger: { warn: () => {} } });
  await s.refreshPolicy();
  return { s, got };
}

/** The adapters' flow for a request with this user agent, guarding /api/ only. */
async function request(s: ReturnType<typeof createSecurity>, path: string, ua: string) {
  const headers = new Headers({ "user-agent": ua });
  const info = fieldsOf(s, headers, path, "GET", "5.5.5.5");
  const r = await middlewareFlow(s, {}, info, headers, { match: (p) => p.startsWith("/api/") });
  return r.deny ? denial(r.deny).status : 200;
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
});
afterEach(() => {
  vi.useRealTimers();
});

describe("blockAgents", () => {
  it("is parsed from the policy, unknown categories dropped", () => {
    expect(normalizePolicy({ version: 1, blockAgents: ["training", "bogus", 3, "search"] })!.blockAgents).toEqual(["training", "search"]);
    expect(normalizePolicy({ version: 1 })!.blockAgents).toEqual([]);
  });

  it("refuses blocked agents on guarded paths", async () => {
    const { s } = await setup("block");
    expect(await s.check({ ip: "5.5.5.5", userAgent: GPTBOT })).toEqual({ allowed: false, reason: "agent", category: "training" });
    expect(await request(s, "/api/x", GPTBOT)).toBe(403);
    expect(await request(s, "/api/x", CHATGPT_USER)).toBe(200);
    expect(await request(s, "/about", GPTBOT)).toBe(200);
    await s.shutdown();
  });

  it("only reports monitored agents as would block", async () => {
    const { s, got } = await setup("monitor");
    expect(await s.check({ ip: "5.5.5.5", userAgent: GPTBOT })).toEqual({ allowed: true, reason: "agent", category: "training", wouldBlock: true });
    expect(await request(s, "/api/x", GPTBOT)).toBe(200);
    await s.shutdown();
    expect(got.filter((e) => e.type === "access.blocked")).toEqual([]);
    expect(got.find((e) => e.type === "access.would_block")).toMatchObject({ ip: "5.5.5.5", attributes: { reason: "agent:training", subjectKind: "ip" } });
  });

  it("lets allowlisted IPs through", async () => {
    const { s } = await setup("block", { allowlist: [{ kind: "ip", value: "5.5.5.5" }] });
    expect(await s.check({ ip: "5.5.5.5", userAgent: GPTBOT })).toEqual({ allowed: true });
    await s.shutdown();
  });

  it("reports refusals as access.blocked, aggregated per IP and category per minute", async () => {
    const { s, got } = await setup("block");
    for (let i = 0; i < 3; i++) await s.check({ ip: "5.5.5.5", userAgent: GPTBOT, route: "/api/x", method: "GET" });
    await s.check({ ip: "6.6.6.6", userAgent: GPTBOT });
    await vi.advanceTimersByTimeAsync(61_000);
    await s.check({ ip: "5.5.5.5", userAgent: GPTBOT });
    await s.shutdown();
    const blocked = got.filter((e) => e.type === "access.blocked");
    expect(blocked.map((e) => [e.ip, e.attributes!.count])).toEqual([["5.5.5.5", 1], ["6.6.6.6", 1], ["5.5.5.5", 2], ["5.5.5.5", 1]]);
    expect(blocked[0]).toMatchObject({ outcome: "blocked", status: 403, route: "/api/x", userAgent: GPTBOT, attributes: { reason: "agent:training", count: 1 } });
  });
});
