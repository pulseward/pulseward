// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { modules } from "@/modules";
import { activeModule, guardRedirect, lastOrgKey, legacyTarget, moduleEnabled, rootTarget, summaryHref, visibleModules, visibleNav, withEnv, withFilters } from "./routing";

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
  it("opens the last org", () => expect(rootTarget(orgs, storage({ [lastOrgKey]: "b" }))).toBe("/b"));
});

describe("permissions", () => {
  const can = (granted: string[]) => (p: string) => granted.includes(p);
  it("shows only products the user may view", () => {
    expect(visibleModules(modules, can(["observe.overview.view", "uptime.overview.view"])).map((m) => m.id)).toEqual(["observe", "uptime"]);
  });
  it("hides disabled products", () => {
    const all = can(modules.map((m) => m.viewPermission));
    expect(visibleModules(modules, all, (id) => id !== "security").map((m) => m.id)).toEqual(["errors", "observe", "uptime"]);
  });
  it("hides nav entries that need a missing permission", () => {
    const errors = modules.find((m) => m.id === "errors")!;
    expect(visibleNav(errors, can([])).map((n) => n.label)).not.toContain("Source maps");
    expect(visibleNav(errors, can(["errors.settings.manage"])).map((n) => n.label)).toContain("Source maps");
  });
});

describe("activeModule", () => {
  it("marks the longest matching entry", () => {
    const { module, entry } = activeModule(modules, "/acme/errors/issues/WEB-123", "acme");
    expect([module?.id, entry?.label]).toEqual(["errors", "Issues"]);
    expect(activeModule(modules, "/acme/errors", "acme").entry?.label).toBe("Overview");
    expect(activeModule(modules, "/acme/web/settings", "acme").module).toBeUndefined();
    expect(activeModule(modules, "/acme/settings", "acme").module).toBeUndefined();
  });
});

describe("legacyTarget", () => {
  it("moves project-first URLs to the org-wide view filtered to the project, keeping the query", () => {
    expect(legacyTarget(modules, "/acme/web/errors/issues", "?env=prod&status=all", "acme", "web")).toBe("/acme/errors/issues?env=prod&status=all&project=web");
    expect(legacyTarget(modules, "/acme/web/observe/logs/", "", "acme", "web")).toBe("/acme/observe/logs?project=web");
  });
  it("leaves the project overview and unknown paths alone", () => {
    expect(legacyTarget(modules, "/acme/web", "", "acme", "web")).toBeNull();
    expect(legacyTarget(modules, "/acme/web/nope", "", "acme", "web")).toBeNull();
  });
});

it("summaryHref filters an overview figure's link to the project, keeping its query", () => {
  expect(summaryHref("a", "uptime", "?status=down", "web")).toBe("/a/uptime?status=down&project=web");
  expect(summaryHref("a", "security", "events?outcome=failed", null)).toBe("/a/security/events?outcome=failed");
  expect(summaryHref("a", "errors", "issues", "web")).toBe("/a/errors/issues?project=web");
  expect(summaryHref("a", "errors", "", null)).toBe("/a/errors");
});

it("withFilters keeps the project filter and environment in links", () => {
  expect(withFilters("/a/errors", { project: "web", env: "prod" })).toBe("/a/errors?project=web&env=prod");
  expect(withFilters("/a/errors", { project: null, env: null })).toBe("/a/errors");
});

it("withEnv keeps the environment in links", () => {
  expect(withEnv("/a/b/errors", "prod")).toBe("/a/b/errors?env=prod");
  expect(withEnv("/a/b/errors", null)).toBe("/a/b/errors");
});

describe("moduleEnabled", () => {
  const projects = [{ slug: "web", disabledModules: ["errors"] }, { slug: "api" }];
  it("is off everywhere when the org disables it", () => {
    expect(moduleEnabled("errors", { disabledModules: ["errors"] }, [{ slug: "api" }], null)).toBe(false);
    expect(moduleEnabled("errors", { disabledModules: ["errors"] }, [{ slug: "api" }], "api")).toBe(false);
  });
  it("follows the selected project", () => {
    expect(moduleEnabled("errors", {}, projects, "web")).toBe(false);
    expect(moduleEnabled("errors", {}, projects, "api")).toBe(true);
  });
  it("stays on unfiltered while any project has it enabled", () => {
    expect(moduleEnabled("errors", {}, projects, null)).toBe(true);
    expect(moduleEnabled("errors", {}, [projects[0]!], null)).toBe(false);
    expect(moduleEnabled("errors", {}, [], null)).toBe(true);
  });
});
