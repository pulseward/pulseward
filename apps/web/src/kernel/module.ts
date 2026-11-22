import type { LucideIcon } from "lucide-react";
import type { RouteObject } from "react-router";

/** One figure on the org overview's product card, e.g. "12 unresolved". */
export type SummaryItem = {
  label: string;
  value: number;
  /** Where the figure leads, relative to /:org/<id> ("issues?status=unresolved"): the rows it counts. */
  path: string;
  /** "danger" for figures that need attention when above 0 (e.g. monitors down). */
  tone?: "danger";
};

/**
 * A product module's UI (Errors, Observe, Security, Uptime, ...). Each module lives in
 * src/modules/<id>/ and exports one ModuleDef from its index.tsx; src/modules/index.ts lists them.
 * The shell renders the product switcher and the module's sidebar from it; a module never
 * touches the shell or another module.
 */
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
   */
  nav: { label: string; path: string; icon?: LucideIcon; permission?: string; project?: boolean }[];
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
   * Live figures for the product card on the org overview, across all projects the user may see.
   * Keep it to one cheap request; errors (e.g. 404 without access) just leave the card without figures.
   */
  summary?: (org: string, signal: AbortSignal) => Promise<SummaryItem[]>;
  /**
   * Set when the module accepts data under /ingest/<id>: project settings then offer API keys for
   * it (a key only opens its own module). `connection` lists what to show with a new key, e.g.
   * the Sentry DSN; without it the key alone is shown. `upload` adds secret upload keys (e.g. for
   * source maps); ingest keys may end up public (a DSN in a browser bundle) and only send data.
   */
  ingest?: {
    connection?: (key: string, origin: string) => { label: string; value: string }[];
    upload?: { label: string; connection?: (key: string, origin: string) => { label: string; value: string }[] };
  };
};
