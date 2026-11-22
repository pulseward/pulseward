// Owned by the shell area: assembles the router from src/core/*/routes.tsx and src/modules.
import { createBrowserRouter, RouterProvider, type RouteObject } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { accountRoutes, authRoutes } from "@/core/auth/routes";
import { onboardingRoutes, orgSettingsRoutes, projectSettingsRoutes } from "@/core/settings/routes";
import { Frame } from "@/core/shell/frame";
import { NotFound, OrgOverview, ProjectIndex, RootRedirect } from "@/core/shell/pages";
import { RequireUser, SessionRoot } from "@/core/shell/session";
import { OrgScope } from "@/core/shell/tenant";
import { modules } from "@/modules";

export const routes: RouteObject[] = [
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
              {
                path: ":project",
                children: [
                  { index: true, element: <ProjectIndex /> },
                  { path: "settings", children: projectSettingsRoutes },
                  ...modules.map((m) => ({ path: m.id, children: m.routes })),
                ],
              },
              { path: "*", element: <NotFound /> },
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
