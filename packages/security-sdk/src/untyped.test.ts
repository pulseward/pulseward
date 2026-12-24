// SPDX-License-Identifier: MIT

import { expect, it } from "vitest";
import { createSecurity } from "./client.js";
import { securityMiddleware } from "./express.js";
import { fieldsOf } from "./http.js";

const policy = { version: 1, refreshSeconds: 60, rules: {}, blocklist: [{ id: "b", kind: "ip", value: "1.2.3.4" }], allowlist: [], clear: [] };
const create = () =>
  createSecurity({ endpoint: "http://x", key: "k", fetch: (async (u: unknown) => new Response(String(u).endsWith("policy") ? JSON.stringify(policy) : "{}")) as typeof fetch });

it("a numeric user ID from an untyped req.user keeps the blocklist working", async () => {
  const s = create();
  await s.refreshPolicy();
  const status = await new Promise<number>((resolve) => {
    const res = { statusCode: 200, setHeader() {}, on() {}, end: () => resolve(res.statusCode) };
    const user = () => ({ userId: 42 as unknown as string });
    securityMiddleware(s, { user })({ url: "/a", headers: {}, ip: "1.2.3.4" } as never, res as never, () => resolve(0));
  });
  expect(status).toBe(403);
});

it("a path starting with // is a path, not a host name", () => {
  const route = (url: string) => fieldsOf(create(), new Headers(), url, "GET").route;
  expect(route("//xmlrpc.php?rsd")).toBe("/xmlrpc.php");
  expect(route("//api/login")).toBe("/api/login");
  expect(route("https://a.example/x?y")).toBe("/x");
});
