import { Navigate, type RouteObject } from "react-router";
import { InstanceAdminPage } from "./account/admin";
import { AccountLayout } from "./account/layout";
import { LinkedAccountsPage } from "./account/linked";
import { ProfilePage } from "./account/profile";
import { SecurityPage } from "./account/security";
import { SessionsPage } from "./account/sessions";
import { TokensPage } from "./account/tokens";
import { ApiReferencePage } from "./account/api";
import { AuthLayout, LoginPage, RegisterPage, ResetPasswordPage, SetupPage, TwoFactorPage } from "./pages";

// Owned by the auth area. The shell mounts these; it never imports anything else from here.

/** Public pages, rendered without the app shell: /login, /login/2fa, /setup, /register, ... */
export const authRoutes: RouteObject[] = [
  {
    element: <AuthLayout />,
    children: [
      { path: "/login", element: <LoginPage /> },
      { path: "/login/2fa", element: <TwoFactorPage /> },
      { path: "/setup", element: <SetupPage /> },
      { path: "/register", element: <RegisterPage /> },
      { path: "/reset-password/:token", element: <ResetPasswordPage /> },
    ],
  },
];

/** Signed-in, tenant-independent pages under /account: profile, password, 2FA, linked accounts, sessions, API tokens, the API reference, and for
 * instance admins the instance's users (admin). */
export const accountRoutes: RouteObject[] = [
  {
    element: <AccountLayout />,
    children: [
      { index: true, element: <Navigate to="profile" replace /> },
      { path: "profile", element: <ProfilePage /> },
      { path: "security", element: <SecurityPage /> },
      { path: "linked", element: <LinkedAccountsPage /> },
      { path: "sessions", element: <SessionsPage /> },
      { path: "tokens", element: <TokensPage /> },
      { path: "api", element: <ApiReferencePage /> },
      // Scalar is large: loaded only here.
      { path: "api/explorer", lazy: async () => ({ Component: (await import("./account/explorer")).ApiExplorerPage }) },
      { path: "admin", element: <InstanceAdminPage /> },
    ],
  },
];
