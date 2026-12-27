// SPDX-License-Identifier: AGPL-3.0-only

import type { RouteObject } from "react-router";

// Owned by the tenancy area. The shell mounts these; it never imports anything else from here.

/** Signed-in pages outside any org: /new (create organization), /invite/:token (accept invitation). */
export const onboardingRoutes: RouteObject[] = [
  { path: "/new", lazy: async () => ({ Component: (await import("./onboarding")).NewOrgPage }) },
  // Also handles signed-out visitors (links to register and sign in).
  { path: "/invite/:token", lazy: async () => ({ Component: (await import("./onboarding")).InvitePage }) },
];

/** Children of /:org/settings: general, members, roles, projects, notifications, audit log, usage, archive. */
export const orgSettingsRoutes: RouteObject[] = [
  {
    lazy: async () => ({ Component: (await import("./org")).OrgSettingsLayout }),
    children: [
      { index: true, lazy: async () => ({ Component: (await import("./org")).OrgGeneralPage }) },
      { path: "members", lazy: async () => ({ Component: (await import("./members")).MembersPage }) },
      { path: "roles", lazy: async () => ({ Component: (await import("./org")).OrgRolesPage }) },
      { path: "projects", lazy: async () => ({ Component: (await import("./org")).OrgProjectsPage }) },
      { path: "notifications", lazy: async () => ({ Component: (await import("./notifications")).NotificationsPage }) },
      { path: "audit", lazy: async () => ({ Component: (await import("./audit")).AuditPage }) },
      { path: "usage", lazy: async () => ({ Component: (await import("@/core/usage/page")).UsagePage }) },
      { path: "archive", lazy: async () => ({ Component: (await import("./archive")).ArchivePage }) },
      { path: "usage/:project", lazy: async () => ({ Component: (await import("@/core/usage/project")).UsageProjectPage }) },
    ],
  },
];

/** Children of /:org/:project/settings: general, environments, API keys. */
export const projectSettingsRoutes: RouteObject[] = [
  {
    lazy: async () => ({ Component: (await import("./project")).ProjectSettingsLayout }),
    children: [
      { index: true, lazy: async () => ({ Component: (await import("./project")).ProjectGeneralPage }) },
      { path: "environments", lazy: async () => ({ Component: (await import("./project")).EnvironmentsPage }) },
      { path: "keys", lazy: async () => ({ Component: (await import("./project")).ApiKeysPage }) },
    ],
  },
];
