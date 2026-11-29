// SPDX-License-Identifier: AGPL-3.0-only

import { createContext } from "react";
import type { Role, Tenant } from "@/kernel/context";

export type Disabling = { disabledModules?: string[] };

export type Scope = {
  org: Tenant & Disabling & { role: Role; requireTwoFactor: boolean };
  projects: (Tenant & Disabling)[];
  /** Of the selected project, or of all projects merged by slug when unfiltered. */
  environments: Tenant[];
  /** Org-wide permissions (role and org-wide grants). */
  permissions: string[];
  /** Project-scoped permissions held per project slug (role, org-wide or project grants). */
  projectPermissions: Record<string, string[]>;
};

/** The projects in which a permission is held, e.g. the projects a product shows. */
export const projectsWith = (scope: Scope, permission: string) =>
  scope.projects.filter((p) => scope.permissions.includes(permission) || scope.projectPermissions[p.slug]?.includes(permission));

/** Shell-internal: the loaded org data the sidebar, header and org overview need beyond TenantCtx. */
export const ScopeCtx = createContext<Scope | null>(null);
