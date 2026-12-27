// SPDX-License-Identifier: AGPL-3.0-only

import { useContext, useEffect, useState, type KeyboardEvent, type ReactNode } from "react";
import { useNavigate } from "react-router";
import { BookOpen, Bot, Building2, Copy, CornerDownLeft, FolderCog, FolderKanban, Globe, Inbox, LayoutGrid, Plug, Plus, Search, Settings, UserRound, type LucideIcon } from "lucide-react";
import { Dialog } from "@a31labs/rax/dialog";
import { Kbd } from "@a31labs/rax/kbd";
import { SearchInput } from "@a31labs/rax/search-input";
import { api } from "@/kernel/api";
import { useCopy } from "@/kernel/copy";
import { entityHref } from "@/kernel/module";
import { TenantCtx, useSession, type Tenant } from "@/kernel/context";
import { modules } from "@/modules";
import { accountPages } from "./account-nav";
import { visibleModules, visibleNav, withFilters } from "./routing";
import { setupPrompt } from "./setup-prompt";
import { ScopeCtx } from "./scope";

// The quick menu (Ctrl/⌘+K): jump to any page, project or organization, start a create action, or
// open an IP or user typed in. Entries come from the same permission-filtered lists as the sidebar
// and pickers, so it offers exactly what a click could reach. Navigation and copying the setup
// prompts only: pages and APIs gate.

export type Entry = {
  group: string;
  label: string;
  /** Where the entry leads; also its identity for entries that `run` something instead. */
  href: string;
  /** Instead of navigating (e.g. copy a setup prompt). Runs inside the key or click event, so the clipboard allows it. */
  run?: () => void;
  icon: LucideIcon;
  hint?: string;
  keywords?: string;
};

const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.userAgent);
const shortcut = isMac ? "⌘K" : "Ctrl+K";

const IPV4 = /^(\d{1,3}\.){3}\d{1,3}$/;
const IPV6 = /^[0-9a-f]*:[0-9a-f:.]*$/i;

/**
 * Entries for what was typed rather than picked: an IP opens its entity page, anything else that
 * could be a user ID or email opens the user page. Only offered inside an organization.
 */
export function typedEntries(org: string, q: string, project: string | null): Entry[] {
  const v = q.trim();
  if (!v || /\s/.test(v)) return [];
  if (IPV4.test(v) || (IPV6.test(v) && v.includes(":")))
    return [
      {
        group: "Open",
        label: v,
        hint: "IP address",
        href: entityHref(org, "ip", v, project),
        icon: Globe,
      },
    ];
  if (v.length >= 3)
    return [
      {
        group: "Open",
        label: v,
        hint: "User",
        href: entityHref(org, "user", v, project),
        icon: UserRound,
      },
    ];
  return [];
}

/** Every typed word must appear in label, group, hint or keywords ("new proj" finds Create project). */
export function filterEntries(entries: Entry[], q: string) {
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  return entries.filter((e) => {
    const hay = `${e.label} ${e.group} ${e.hint ?? ""} ${e.keywords ?? ""}`.toLowerCase();
    return words.every((w) => hay.includes(w));
  });
}

/** The quick menu with its top bar trigger; the shortcut works anywhere in the signed-in frame. */
export function CommandPalette() {
  const tenant = useContext(TenantCtx);
  const session = useSession();
  const scope = useContext(ScopeCtx);
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const [orgs, setOrgs] = useState<Tenant[]>([]);
  const copy = useCopy();

  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      // key?: Chrome's autofill dispatches keydown events without one.
      if (e.key?.toLowerCase() !== "k" || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey || e.defaultPrevented) return;
      e.preventDefault();
      setQ("");
      setActive(0);
      setOpen((o) => !o);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  useEffect(() => {
    if (!open) return;
    const ac = new AbortController();
    api<{ orgs: Tenant[] }>("/api/v1/orgs", { signal: ac.signal }).then(
      (r) => setOrgs(r.orgs),
      () => {}, // ponytail: the organizations group just stays empty
    );
    return () => ac.abort();
  }, [open]);

  useEffect(() => {
    if (open) document.getElementById(`quick-menu-${active}`)?.scrollIntoView({ block: "nearest" });
  }, [open, active]);

  const entries: Entry[] = [];
  const org = tenant?.org;
  if (tenant && org) {
    const { can, project, environment: env } = tenant;
    const o = `/${org.slug}`;
    const keep = { project: project?.slug, env };
    if (can("tenancy.projects.manage"))
      entries.push({
        group: "Actions",
        label: "Create project",
        href: `${o}/settings/projects?new`,
        icon: Plus,
        keywords: "add new",
      });
    if (can("notify.channels.manage"))
      entries.push({
        group: "Actions",
        label: "Add notification channel",
        href: `${o}/settings/notifications?edit=new`,
        icon: Plus,
        keywords: "new slack discord webhook alphorn teams",
      });
    entries.push({
      group: "Pages",
      label: "Overview",
      hint: org.name,
      href: o,
      icon: LayoutGrid,
      keywords: "home dashboard",
    });
    entries.push({
      group: "Pages",
      label: "Inbox",
      href: withFilters(`${o}/inbox`, { project: project?.slug }),
      icon: Inbox,
      keywords: "open incidents assigned to me work todo",
    });
    // Setup & AI: connecting apps by hand (Connect pages) or with a coding assistant (prompts, MCP).
    const products = visibleModules(modules, can, tenant.moduleEnabled);
    const where = { origin: window.location.origin, org, project };
    const setup = "Setup & AI";
    entries.push({
      group: setup,
      label: "Connect your apps",
      hint: "Every product, step by step",
      href: withFilters(`${o}/connect`, { project: project?.slug }),
      icon: Plug,
      keywords: "setup integrate install onboarding",
    });
    if (products.some((m) => m.setupPrompt)) {
      entries.push({
        group: setup,
        label: "Copy AI setup prompt",
        hint: "All products, for your coding assistant",
        href: "#prompt",
        run: () => void copy(setupPrompt(products, where), "Setup prompt copied"),
        icon: Bot,
        keywords: "ai claude cursor copilot agent llm",
      });
    }
    entries.push({
      group: setup,
      label: "Connect via MCP",
      hint: "Let an AI assistant set Pulseward up",
      href: `/${org.slug}/connect?way=mcp${project ? `&project=${project.slug}` : ""}`,
      icon: Bot,
      keywords: "ai mcp token claude cursor agent",
    });
    for (const m of products) {
      if (m.nav.some((n) => n.path === "connect"))
        entries.push({
          group: setup,
          label: `Set up ${m.label}`,
          hint: m.description,
          href: withFilters(`${o}/${m.id}/connect`, keep),
          icon: m.icon,
          keywords: "connect setup install key",
        });
      if (m.setupPrompt)
        entries.push({
          group: setup,
          label: `Copy ${m.label} setup prompt`,
          hint: "For your coding assistant",
          href: `#prompt-${m.id}`,
          run: () => void copy(setupPrompt([m], where), `${m.label} setup prompt copied`),
          icon: Copy,
          keywords: "ai claude cursor copilot agent llm",
        });
    }
    entries.push({
      group: setup,
      label: "API explorer",
      hint: "Try the REST API",
      href: "/account/api/explorer",
      icon: BookOpen,
      keywords: "openapi reference docs rest",
    });
    for (const m of products) {
      // A product's Connect page is listed under Setup & AI.
      for (const n of visibleNav(m, can).filter((n) => n.path !== "connect")) {
        entries.push({
          group: m.label,
          label: n.path ? n.label : m.label,
          hint: n.path ? m.label : m.description,
          href: withFilters(`${o}/${m.id}${n.path ? `/${n.path}` : ""}`, keep),
          icon: n.icon ?? m.icon,
        });
      }
    }
    for (const p of scope?.projects ?? []) {
      entries.push({
        group: "Projects",
        label: p.name,
        hint: p.slug,
        href: `${o}/${p.slug}`,
        icon: FolderKanban,
      });
    }
    if (project && can("tenancy.project.view")) {
      entries.push({
        group: "Settings",
        label: `${project.name} settings`,
        href: `${o}/${project.slug}/settings`,
        icon: FolderCog,
        keywords: "project environments keys",
      });
      if (can("tenancy.keys.manage"))
        entries.push({
          group: "Settings",
          label: "API keys",
          hint: project.name,
          href: `${o}/${project.slug}/settings/keys`,
          icon: FolderCog,
          keywords: "dsn ingest",
        });
    }
    const orgSettings: [string, string, string, string?][] = [
      ["general", "Organization settings", "tenancy.org.view", "products"],
      ["members", "Members", "tenancy.members.view", "invite people users"],
      ["roles", "Roles", "tenancy.org.view", "permissions"],
      ["notifications", "Notifications", "notify.channels.view", "channels slack webhook"],
      ["audit", "Audit log", "audit.log.view", "history"],
      ["usage", "Usage", "usage.org.view", "quota limits retention"],
      ["archive", "Archive", "archive.settings.manage", "s3 bucket backup export retention"],
    ];
    for (const [path, label, permission, keywords] of orgSettings) {
      if (can(permission))
        entries.push({
          group: "Settings",
          label,
          hint: path === "general" ? org.name : "Organization",
          href: `${o}/settings/${path}`,
          icon: Settings,
          keywords,
        });
    }
  }
  for (const x of orgs) {
    if (x.slug !== org?.slug)
      entries.push({
        group: "Organizations",
        label: x.name,
        hint: "Switch",
        href: `/${x.slug}`,
        icon: Building2,
      });
  }
  entries.push({
    group: "Actions",
    label: "Create organization",
    href: "/new",
    icon: Plus,
    keywords: "add new org",
  });
  for (const n of accountPages(session.user?.instanceAdmin))
    entries.push({
      group: "Account",
      label: n.label,
      href: `/account/${n.path}`,
      icon: n.icon,
    });

  const typed = org ? typedEntries(org.slug, q, tenant.project?.slug ?? null) : [];
  // IDs a product recognises by their shape (short IDs, trace IDs): pattern checks only, no requests.
  const ids: Entry[] = [];
  const v = q.trim();
  if (tenant && org && v && !/\s/.test(v)) {
    for (const m of visibleModules(modules, tenant.can, tenant.moduleEnabled)) {
      const slugs = (tenant.projectsWith?.(m.viewPermission) ?? []).map((p) => p.slug);
      for (const r of m.lookup?.(v, slugs) ?? [])
        ids.push({
          group: "Open",
          label: r.label,
          hint: `${m.label} ${r.hint}`,
          href: withFilters(`/${org.slug}/${m.id}/${r.path}`, { env: tenant.environment }),
          icon: m.icon,
        });
    }
  }
  // A recognised ID or IP is surely what was meant: first. "Open user" is a fallback: last.
  const ip = typed.filter((e) => e.icon === Globe);
  const shown = [...ids, ...ip, ...filterEntries(entries, q), ...typed.filter((e) => e.icon !== Globe)];
  // Keep groups together in their first-seen order (Actions are pushed in two places).
  const order = [...new Set(shown.map((e) => e.group))];
  shown.sort((a, b) => order.indexOf(a.group) - order.indexOf(b.group));
  const current = Math.min(active, Math.max(shown.length - 1, 0));

  const go = (e: Entry) => {
    setOpen(false);
    if (e.run) e.run();
    else navigate(e.href);
  };
  const onKeyDown = (e: KeyboardEvent) => {
    const n = Math.max(shown.length, 1);
    if (e.key === "ArrowDown") setActive((current + 1) % n);
    else if (e.key === "ArrowUp") setActive((current - 1 + n) % n);
    else if (e.key === "Home") setActive(0);
    else if (e.key === "End") setActive(n - 1);
    else if (e.key === "Enter" && shown[current]) go(shown[current]);
    else return;
    e.preventDefault();
  };

  const list: ReactNode[] = [];
  shown.forEach((e, i) => {
    if (e.group !== shown[i - 1]?.group) {
      list.push(
        <li key={`g:${e.group}`} role="presentation" className="px-3 pt-3 pb-1 text-xs font-medium text-ink-2 first:pt-1">
          {e.group}
        </li>,
      );
    }
    const on = i === current;
    list.push(
      <li
        key={`${e.group}:${e.href}:${e.label}`}
        id={`quick-menu-${i}`}
        role="option"
        aria-selected={on}
        onMouseMove={() => setActive(i)}
        onClick={() => go(e)}
        className={`flex cursor-pointer items-center gap-3 rounded-ctl px-3 py-2 text-sm ${on ? "bg-surface-2 text-ink" : "text-ink-2"}`}
      >
        <span className={`grid size-7 shrink-0 place-items-center rounded-ctl border border-line ${on ? "bg-surface text-accent" : "text-ink-3"}`}>
          <e.icon aria-hidden className="size-4" />
        </span>
        <span className="min-w-0 flex-1 truncate">
          <span className="font-medium text-ink">{e.label}</span>
          {e.hint && <span className="ml-2 text-ink-2">{e.hint}</span>}
        </span>
        {on && <CornerDownLeft aria-hidden className="size-4 shrink-0 text-ink-3" />}
      </li>,
    );
  });

  return (
    <>
      <button
        type="button"
        onClick={() => {
          setQ("");
          setActive(0);
          setOpen(true);
        }}
        aria-label={`Quick menu (${shortcut})`}
        className="flex h-[var(--rax-h-ctl-sm)] min-w-[var(--rax-h-ctl-sm)] items-center justify-center gap-2 rounded-ctl border border-line px-2 py-1 text-sm text-ink-2 hover:bg-surface-2 hover:text-ink"
      >
        <Search aria-hidden className="size-4" />
        <span className="hidden lg:inline">Jump to…</span>
        <Kbd className="hidden lg:inline">{shortcut}</Kbd>
      </button>
      <Dialog
        open={open}
        onOpenChange={setOpen}
        title="Quick menu"
        // The title is for screen readers; the search field says what the dialog does.
        size="lg"
        className="[&>:first-child]:sr-only"
      >
        <SearchInput
          value={q}
          onValueChange={(v) => {
            setQ(v);
            setActive(0);
          }}
          onKeyDown={onKeyDown}
          placeholder={org ? "Jump to a page or action, or paste an ID, IP or user…" : "Jump to an organization or page…"}
          aria-label="Search pages and actions"
          role="combobox"
          aria-expanded
          aria-controls="quick-menu-list"
          aria-activedescendant={shown.length ? `quick-menu-${current}` : undefined}
          autoComplete="off"
          autoFocus
        />
        <ul id="quick-menu-list" role="listbox" aria-label="Results" className="mt-2 max-h-[55dvh] overflow-y-auto overscroll-contain">
          {list.length ? list : <li className="px-3 py-8 text-center text-sm text-ink-3">Nothing matches “{q}”.</li>}
        </ul>
        <div className="flex items-center justify-between gap-4 border-t border-line pt-3 text-xs text-ink-3">
          <span className="hidden items-center gap-1 sm:flex">
            <Kbd>↑</Kbd>
            <Kbd>↓</Kbd> navigate <Kbd>↵</Kbd> open <Kbd>Esc</Kbd> close
          </span>
          <span className="hidden items-center gap-1 sm:flex">
            Open anywhere with <Kbd>{shortcut}</Kbd>
          </span>
        </div>
      </Dialog>
    </>
  );
}
