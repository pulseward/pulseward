// SPDX-License-Identifier: AGPL-3.0-only

import { Navigate, type RouteObject } from "react-router";
import { AccountLayout } from "./account/layout";
import { AuthLayout, ForgotPasswordPage, LoginPage, RegisterPage, ResetPasswordPage, SetupPage, TwoFactorPage, VerifyEmailPage } from "./pages";

// Owned by the auth area. The shell mounts these and shows SetupToken on the Connect page, the org settings ask passkeysAvailable; nothing else is imported from here.
export { SetupToken } from "./account/setup-token";
export { passkeysAvailable } from "./passkeys";

/** Public pages, rendered without the app shell: /login, /login/2fa, /setup, /register, ... */
export const authRoutes: RouteObject[] = [
  {
    element: <AuthLayout />,
    children: [
      { path: "/login", element: <LoginPage /> },
      { path: "/login/2fa", element: <TwoFactorPage /> },
      { path: "/setup", element: <SetupPage /> },
      { path: "/register", element: <RegisterPage /> },
      { path: "/forgot-password", element: <ForgotPasswordPage /> },
      { path: "/reset-password/:token", element: <ResetPasswordPage /> },
      { path: "/verify-email/:token", element: <VerifyEmailPage /> },
    ],
  },
];

/** Signed-in, tenant-independent pages under /account: profile, password, 2FA, linked accounts, sessions, notifications, API tokens, the API reference, and for
 * instance admins the instance's users (admin). */
export const accountRoutes: RouteObject[] = [
  {
    element: <AccountLayout />,
    // Pages load on first visit (the 2FA page's QR code library and the tables stay out of the initial bundle).
    children: [
      { index: true, element: <Navigate to="profile" replace /> },
      { path: "profile", lazy: async () => ({ Component: (await import("./account/profile")).ProfilePage }) },
      { path: "security", lazy: async () => ({ Component: (await import("./account/security")).SecurityPage }) },
      { path: "linked", lazy: async () => ({ Component: (await import("./account/linked")).LinkedAccountsPage }) },
      { path: "sessions", lazy: async () => ({ Component: (await import("./account/sessions")).SessionsPage }) },
      { path: "notifications", lazy: async () => ({ Component: (await import("./account/notifications")).NotificationsPage }) },
      { path: "tokens", lazy: async () => ({ Component: (await import("./account/tokens")).TokensPage }) },
      { path: "api", lazy: async () => ({ Component: (await import("./account/api")).ApiReferencePage }) },
      // Scalar is large: loaded only here.
      { path: "api/explorer", lazy: async () => ({ Component: (await import("./account/explorer")).ApiExplorerPage }) },
      { path: "admin", lazy: async () => ({ Component: (await import("./account/admin")).InstanceAdminPage }) },
    ],
  },
];
