// Owned by the shell area: assembles the router from src/core/*/routes.tsx and src/modules.
import { createBrowserRouter, RouterProvider, type RouteObject } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { accountRoutes, authRoutes } from "@/core/auth/routes";
import { onboardingRoutes, orgSettingsRoutes, projectSettingsRoutes } from "@/core/settings/routes";
import { Frame } from "@/core/shell/frame";
import { IpPage, UserPage } from "@/core/shell/entities";
import { LegacyRedirect, OrgOverview, RootRedirect } from "@/core/shell/pages";
import { RequireUser, SessionRoot } from "@/core/shell/session";
import { OrgScope } from "@/core/shell/tenant";
import { modules } from "@/modules";

export const routes: RouteObject[] = [
  // Public module pages (status pages): no session, no frame.
  ...modules.flatMap((m) => m.publicRoutes ?? []),
  {
    element: <SessionRoot />,
    children: [
      ...authRoutes, // public, without the frame
      {
        element: <RequireUser />,
        children: [
          {
            element: <Frame />,
            children: [
              { index: true, element: <RootRedirect /> },
              ...onboardingRoutes,
              { path: "account", children: accountRoutes },
            ],
          },
          {
            path: ":org",
            element: <OrgScope />, // provides TenantCtx and renders the frame
            children: [
              { index: true, element: <OrgOverview /> },
              { path: "settings", children: orgSettingsRoutes },
              // Product views are org-wide; the project filter is the ?project= query parameter.
              ...modules.map((m) => ({ path: m.id, children: m.routes })),
              // Entities spanning modules (ModuleDef.entities); "ip" and "user" are reserved project slugs.
              { path: "ip/:ip", element: <IpPage /> },
              { path: "user/:user", element: <UserPage /> },
              {
                path: ":project",
                children: [
                  { path: "settings", children: projectSettingsRoutes },
                  // Links of the project-first model (/:org/:project/<module>/...) keep working.
                  { index: true, element: <LegacyRedirect /> },
                  { path: "*", element: <LegacyRedirect /> },
                ],
              },
            ],
          },
        ],
      },
    ],
  },
];

const router = createBrowserRouter(routes);

export function App() {
  return (
    <ToastProvider>
      <RouterProvider router={router} />
    </ToastProvider>
  );
}
