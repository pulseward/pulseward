import type { LucideIcon } from "lucide-react";
import type { RouteObject } from "react-router";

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
  /** Sidebar entries. `path` is relative to /:org/:project/<id> ("" = module home). */
  nav: { label: string; path: string; icon?: LucideIcon; permission?: string }[];
  /** Child routes of /:org/:project/<id>. Use lazy imports for anything heavy. */
  routes: RouteObject[];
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
