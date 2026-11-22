import { describe, expect, it } from "vitest";
import { modules } from "@/modules";
import { activeModule, guardRedirect, lastOrgKey, lastProjectKey, rootTarget, visibleModules, visibleNav, withEnv } from "./routing";

describe("guardRedirect", () => {
  const user = { id: "u1" };
  it("sends everyone to setup while no user exists", () => {
    expect(guardRedirect({ user: null, needsSetup: true }, "/acme", "")).toBe("/setup");
    expect(guardRedirect({ user: null, needsSetup: true }, "/setup", "")).toBeNull();
  });
  it("sends signed-out visitors to login with the current path and query", () => {
    expect(guardRedirect({ user: null, needsSetup: false }, "/acme/web/errors", "?env=prod")).toBe("/login?redirect=%2Facme%2Fweb%2Ferrors%3Fenv%3Dprod");
  });
  it("lets signed-out visitors open an invitation", () => {
    expect(guardRedirect({ user: null, needsSetup: false }, "/invite/abc", "")).toBeNull();
  });
  it("renders signed-in pages", () => {
    expect(guardRedirect({ user, needsSetup: false }, "/acme", "")).toBeNull();
  });
});

describe("rootTarget", () => {
  const orgs = [{ slug: "a" }, { slug: "b" }];
  const storage = (m: Record<string, string>) => (k: string) => m[k] ?? null;
  it("opens onboarding without orgs", () => expect(rootTarget([], storage({}))).toBe("/new"));
  it("falls back to the first org", () => expect(rootTarget(orgs, storage({}))).toBe("/a"));
  it("ignores a remembered org the user left", () => expect(rootTarget(orgs, storage({ [lastOrgKey]: "gone" }))).toBe("/a"));
  it("opens the last org and its last project", () =>
    expect(rootTarget(orgs, storage({ [lastOrgKey]: "b", [lastProjectKey("b")]: "web" }))).toBe("/b/web"));
});

describe("permissions", () => {
  const can = (granted: string[]) => (p: string) => granted.includes(p);
  it("shows only products the user may view", () => {
    expect(visibleModules(modules, can(["observe.overview.view", "uptime.overview.view"])).map((m) => m.id)).toEqual(["observe", "uptime"]);
  });
  it("hides nav entries that need a missing permission", () => {
    const errors = modules.find((m) => m.id === "errors")!;
    expect(visibleNav(errors, can([])).map((n) => n.label)).not.toContain("Settings");
    expect(visibleNav(errors, can(["errors.settings.manage"])).map((n) => n.label)).toContain("Settings");
  });
});

describe("activeModule", () => {
  it("marks the longest matching entry", () => {
    const { module, entry } = activeModule(modules, "/acme/web/errors/issues/123", "acme", "web");
    expect([module?.id, entry?.label]).toEqual(["errors", "Issues"]);
    expect(activeModule(modules, "/acme/web/errors", "acme", "web").entry?.label).toBe("Overview");
    expect(activeModule(modules, "/acme/web/settings", "acme", "web").module).toBeUndefined();
  });
});

it("withEnv keeps the environment in links", () => {
  expect(withEnv("/a/b/errors", "prod")).toBe("/a/b/errors?env=prod");
  expect(withEnv("/a/b/errors", null)).toBe("/a/b/errors");
});
