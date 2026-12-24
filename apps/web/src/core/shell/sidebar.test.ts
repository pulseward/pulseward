// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom

import { expect, it } from "vitest";
import { phoneRail } from "./sidebar";

const item = (label: string, current = false) => ({ label, href: `/${label}`, icon: null, current });

it("moves Connect and Settings into the user menu on a crowded phone bottom bar", () => {
  const nav = { rail: ["Overview", "Inbox", "Errors", "Observe", "Security", "Uptime"].map((l) => item(l)), railEnd: [item("Connect"), item("Settings", true)] };
  expect(phoneRail(nav, false)).toEqual({ railEnd: nav.railEnd, moved: [] });
  expect(phoneRail(nav, true)).toEqual({ railEnd: [nav.railEnd[1]], moved: [nav.railEnd[0]] });
  const few = { ...nav, rail: nav.rail.slice(0, 3) };
  expect(phoneRail(few, true).moved).toEqual([]);
});
