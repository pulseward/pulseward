// SPDX-License-Identifier: MIT

import { expect, it } from "vitest";
import pkg from "../package.json" with { type: "json" };
import { VERSION } from "./version.js";

it("VERSION is the package version (bump both together)", () => {
  expect(VERSION).toBe(pkg.version);
});
