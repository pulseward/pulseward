// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { expect, it } from "vitest";
import { claimReload, isStaleChunk } from "./route-error";

it("recognises stale chunk errors of every engine", () => {
  expect(
    isStaleChunk(new TypeError("Failed to fetch dynamically imported module: /assets/x.js")),
  ).toBe(true);
  expect(
    isStaleChunk(new TypeError("error loading dynamically imported module: /assets/x.js")),
  ).toBe(true);
  expect(isStaleChunk(new TypeError("Importing a module script failed."))).toBe(true);
  expect(isStaleChunk(new Error("boom"))).toBe(false);
  expect(isStaleChunk("Failed to fetch dynamically imported module")).toBe(false);
});

it("reloads at most once per 10 seconds", () => {
  sessionStorage.clear();
  expect(claimReload(100_000)).toBe(true);
  expect(claimReload(105_000)).toBe(false); // chunk still missing after the reload: no loop
  expect(claimReload(110_000)).toBe(true);
});
