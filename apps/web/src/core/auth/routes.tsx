import type { RouteObject } from "react-router";

// Owned by the auth area. The shell mounts these; it never imports anything else from here.

/** Public pages, rendered without the app shell: /login, /login/2fa, /setup, /register, ... */
export const authRoutes: RouteObject[] = [];

/** Signed-in, tenant-independent pages under /account: profile, password, 2FA, linked accounts, sessions. */
export const accountRoutes: RouteObject[] = [];
