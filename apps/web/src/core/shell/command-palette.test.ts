// SPDX-License-Identifier: AGPL-3.0-only

import { Plus } from "lucide-react";
import { describe, expect, it } from "vitest";
import { filterEntries, typedEntries, type Entry } from "./command-palette";

const e = (label: string, group: string, keywords?: string): Entry => ({
  label,
  group,
  keywords,
  href: `/${label}`,
  icon: Plus,
});

describe("quick menu", () => {
  it("needs every typed word somewhere in the entry", () => {
    const all = [e("Create project", "Actions", "add new"), e("Issues", "Errors"), e("Members", "Settings", "invite")];
    expect(filterEntries(all, "new proj").map((x) => x.label)).toEqual(["Create project"]);
    expect(filterEntries(all, "errors").map((x) => x.label)).toEqual(["Issues"]);
    expect(filterEntries(all, "invite").map((x) => x.label)).toEqual(["Members"]);
    expect(filterEntries(all, "")).toHaveLength(3);
  });

  it("opens typed IPs and users on their entity pages", () => {
    expect(typedEntries("acme", "10.0.0.1", null)[0]).toMatchObject({
      hint: "IP address",
      href: "/acme/ip/10.0.0.1",
    });
    expect(typedEntries("acme", "2001:db8::1", "web")[0]).toMatchObject({
      hint: "IP address",
      href: "/acme/ip/2001%3Adb8%3A%3A1?project=web",
    });
    expect(typedEntries("acme", "a@b.co", null)[0]).toMatchObject({
      hint: "User",
      href: "/acme/user/a%40b.co",
    });
    expect(typedEntries("acme", "two words", null)).toEqual([]);
    expect(typedEntries("acme", "ab", null)).toEqual([]);
  });
});
