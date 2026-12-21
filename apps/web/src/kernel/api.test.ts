// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, expect, it, vi } from "vitest";
import { api, onSignedOut } from "./api";

afterEach(() => vi.unstubAllGlobals());

const answer = (body: BodyInit | null, status = 200) => vi.stubGlobal("fetch", async () => new Response(body, { status }));

it("rejects a success whose body cannot be read, and takes an empty one as no data", async () => {
  answer("<html>Sign in to the proxy</html>");
  await expect(api("/x")).rejects.toMatchObject({ code: "bad_response" });
  answer(new ReadableStream({ start: (c) => c.error(new TypeError("connection cut")) }));
  await expect(api("/x")).rejects.toThrow("connection cut");
  answer("", 202);
  expect(await api("/x")).toBeUndefined();
  answer(null, 204);
  expect(await api("/x")).toBeUndefined();
});

it("reports an ended session, but not a wrong password", async () => {
  const ended = vi.fn();
  const stop = onSignedOut(ended);
  answer(JSON.stringify({ error: { code: "invalid_credentials", message: "Wrong." } }), 401);
  await expect(api("/x")).rejects.toMatchObject({ status: 401 });
  expect(ended).not.toHaveBeenCalled();
  answer(JSON.stringify({ error: { code: "unauthenticated", message: "Sign in to continue." } }), 401);
  await expect(api("/x")).rejects.toMatchObject({ status: 401 });
  expect(ended).toHaveBeenCalledOnce();
  stop();
  await expect(api("/x")).rejects.toMatchObject({ status: 401 });
  expect(ended).toHaveBeenCalledOnce();
});
