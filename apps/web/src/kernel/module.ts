// SPDX-License-Identifier: AGPL-3.0-only

import type { ComponentType } from "react";
import type { LucideIcon } from "lucide-react";
import type { RouteObject } from "react-router";
import type { Person } from "./format";

/** One row of the Inbox (/:org/inbox): something open in a product that needs attention. */
export type InboxItem = {
  id: string;
  title: string;
  /** Second line, e.g. the culprit or the cause. */
  detail?: string;
  /** Project slug. */
  project: string;
  /** Badge text and tone, e.g. "Regressed" / "danger", "High" / "warn". */
  label: string;
  tone: "danger" | "warn" | "info";
  /** When it started or was last seen (ISO); the Inbox sorts by it, newest first. */
  since: string;
  /** Relative to /:org/<id>, like Summary paths; the shell adds the project filter. */
  path: string;
  /** Undefined for things nobody can be assigned to (Observe alerts). */
  assignee?: Person | null;
};

/**
 * A product's part of the Inbox: its items (about 10) and links to the full filtered lists. `total`
 * = how many match when known, `more` = more match than `items` (count unknown): the Inbox then says
 * "Showing N of M" (or "the first N") instead of cutting silently.
 */
export type InboxSection = { items: InboxItem[]; links: { label: string; path: string }[]; total?: number; more?: boolean };

/** The product card's figures, and whether the product ever received data in the scope (else the card shows the setup). */
export type Summary = { items: SummaryItem[]; setUp: boolean };

/** One figure on the org overview's product card, e.g. "12 unresolved". */
export type SummaryItem = {
  label: string;
  value: number;
  /** Where the figure leads, relative to /:org/<id> ("issues?status=unresolved"): the rows it counts. */
  path: string;
  /**
   * "danger" (or "warn") for figures that need attention when above 0 (e.g. monitors down), "ok"
   * for the healthy rest. A panel without trends whose figures all have a tone draws their shares
   * as one bar (e.g. monitors down / degraded / up).
   */
  tone?: "danger" | "warn" | "ok";
  /** The figure over the counted period, oldest first (e.g. hourly events): drawn in the panel's chart. */
  trend?: number[];
  /** Time of the first trend bucket (ISO) and the bucket size in seconds: give the chart its time axis. */
  trendStart?: string;
  trendStep?: number;
};

/** Subjects that span modules; each has a core page the shell renders (see ModuleDef.entities). */
export type EntityKind = "ip" | "user";

/** What an entity page passes to a module's `EntitySection.markdown`: the entity and the page's filters. */
export type EntityContext = { org: string; project: string | null; environment: string | null; value: string };

/**
 * A module's part of a core entity page (/:org/ip/<ip>, /:org/user/<id or email>). The shell
 * renders the sections of the modules the user may see, in module order, below a common header.
 */
export type EntitySection = {
  /** The section (usually one or a few Panels), loading from the module's own APIs. */
  Section: ComponentType<{ value: string }>;
  /**
   * What the module knows about the entity as Markdown (a "## <Module>" section), for the page's
   * Copy for AI. Called outside React: load with `api()`; errors leave the module out.
   */
  markdown?: (ctx: EntityContext) => Promise<string>;
};

/** The core page of an entity, keeping the project filter. Link every IP and user shown to it. */
export function entityHref(org: string, kind: EntityKind, value: string, project?: string | null) {
  const q = project ? `?project=${encodeURIComponent(project)}` : "";
  return `/${org}/${kind}/${encodeURIComponent(value)}${q}`;
}

/**
 * A product module's UI (Errors, Observe, Security, Uptime, ...). Each module lives in
 * src/modules/<id>/ and exports one ModuleDef from its index.tsx; src/modules/index.ts lists them.
 * The shell renders the product switcher and the module's sidebar from it; a module never
 * touches the shell or another module.
 */
/** The org and project slugs a new key belongs to. */
export type KeyScope = { org: string; project: string };

export type ModuleDef = {
  /** Same as the server module ID: URL segment and permission prefix. */
  id: string;
  label: string;
  /** One line for the org overview tiles. */
  description: string;
  icon: LucideIcon;
  /** Permission needed to see the product at all, e.g. "security.overview.view". */
  viewPermission: string;
  /**
   * Sidebar entries. `path` is relative to /:org/<id> ("" = module home). `project`: the page is
   * per-project configuration (alerts, settings); without a project filter the shell asks for one.
   * `settings`: a configuration page (alert rules, per-project settings), listed under "Configure"
   * after the data pages; the entry with path "connect" always comes last.
   */
  nav: { label: string; path: string; icon?: LucideIcon; permission?: string; project?: boolean; settings?: boolean }[];
  /** Child routes of /:org/<id>. Use lazy imports for anything heavy. */
  routes: RouteObject[];
  /**
   * Top-level routes outside the dashboard, without sign-in and without TenantCtx (e.g. Uptime's
   * public status pages at /status/:slug). Their first segment must be a reserved org slug.
   */
  publicRoutes?: RouteObject[];
  /**
   * The module's views are org-wide: they work without a project filter (useTenant().project null
   * = all projects) and call OrgWide API routes. Until a module sets it, the shell asks for a
   * project before rendering its pages (migration flag; every module ends up setting it).
   */
  orgWide?: boolean;
  /**
   * Live figures for the product card on the org and project overviews: across all projects the
   * user may see, or only `project` (slug, pass it as `?project=`). Keep it to one cheap request;
   * errors (e.g. 404 without access) just leave the card without figures.
   */
  summary?: (org: string, signal: AbortSignal, project?: string) => Promise<Summary>;
  /**
   * The product's own picture under the summary figures, instead of the trend chart or share bar
   * (Uptime: each monitor with its recent checks). About 140px high like the chart; lazy-load it.
   */
  SummaryView?: ComponentType<{ org: string; project: string | null }>;
  /**
   * The product's part of the Inbox: what needs attention (`mine` false) or is assigned to the
   * signed-in user (`mine` true), across the projects the user may see or only `project`. Few cheap
   * requests to the module's own list APIs; null = nothing of that kind (e.g. no assignees).
   */
  inbox?: (org: string, signal: AbortSignal, opts: { mine: boolean; project?: string }) => Promise<InboxSection | null>;
  /**
   * The module's integration prompt for a coding assistant working in the user's app (Markdown,
   * this server's URLs filled in from `origin`), also shown on the module's Connect page. The shell
   * joins the prompts of the visible modules into the overview's setup prompt. Lazy-load the text.
   */
  setupPrompt?: (origin: string) => Promise<string>;
  /** Sections on the core entity pages (IP, user), each from the module's own data. */
  entities?: Partial<Record<EntityKind, EntitySection>>;
  /**
   * What a value typed into the quick menu (Ctrl/⌘+K) opens in this module, recognised by its shape
   * alone: it runs on every keystroke, so no requests. `path` is relative to /:org/<id> (the shell
   * keeps the filters); `projects` are the slugs the user may see.
   */
  lookup?: (q: string, projects: string[]) => { label: string; hint: string; path: string }[];
  /**
   * Set when the module accepts data under /ingest/<id>: project settings then offer API keys for
   * it (a key only opens its own module). `connection` lists what to show with a new key, e.g.
   * the Sentry DSN; without it the key alone is shown. `upload` adds secret upload keys (e.g. for
   * source maps); ingest keys may end up public (a DSN in a browser bundle) and only send data.
   */
  ingest?: {
    connection?: (key: string, origin: string) => { label: string; value: string }[];
    /** The app's `.env` lines for a new ingest key (lazy: taken from the Connect page's snippets). Set = part of "Create keys for all products". */
    env?: (key: string, origin: string, where: KeyScope) => Promise<string>;
    upload?: {
      label: string;
      connection?: (key: string, origin: string) => { label: string; value: string }[];
      /** CI-only env lines for a new upload key. */
      env?: (key: string, origin: string, where: KeyScope) => Promise<string>;
    };
  };
  /**
   * Puts a new notification channel to use at once: Organization settings > Notifications offers it
   * as a checkbox when creating a channel, to users holding `permission`, and calls `apply` with the
   * created channel's ID (e.g. Uptime adds it to its default alert channels).
   */
  channelDefaults?: { label: string; hint: string; permission: string; apply: (org: string, channelId: string) => Promise<void> };
  /**
   * "Finish setup" (Connect page with a project, banner on the project overview): whether the project
   * has an alert rule of this product (`has`), and `create` sets up the recommended rule
   * (`recommended`, one line) sending to the given channels. Shown to holders of `permission` there.
   */
  alerts?: {
    permission: string;
    recommended: string;
    has: (org: string, project: string) => Promise<boolean>;
    create: (org: string, project: string, channels: string[]) => Promise<void>;
  };
};
