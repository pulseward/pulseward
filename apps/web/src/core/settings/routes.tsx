import type { RouteObject } from "react-router";

// Owned by the tenancy area. The shell mounts these; it never imports anything else from here.

/** Signed-in pages outside any org: /new (create organization), /invite/:token (accept invitation). */
export const onboardingRoutes: RouteObject[] = [];

/** Children of /:org/settings: general, members, roles & permissions, audit log. */
export const orgSettingsRoutes: RouteObject[] = [];

/** Children of /:org/:project/settings: general, environments, API keys, access. */
export const projectSettingsRoutes: RouteObject[] = [];
