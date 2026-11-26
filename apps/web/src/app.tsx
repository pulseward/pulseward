// Owned by the shell area: assembles the router from src/core/*/routes.tsx and src/modules.
import { createBrowserRouter, Link, Outlet, RouterProvider, type RouteObject } from "react-router";
import { LinkProvider, type LinkRender } from "@a31labs/rax/link";
import { ToastProvider } from "@a31labs/rax/toast";
import { accountRoutes, authRoutes } from "@/core/auth/routes";
import { onboardingRoutes, orgSettingsRoutes, projectSettingsRoutes } from "@/core/settings/routes";
import { Frame } from "@/core/shell/frame";
import { IpPage, UserPage } from "@/core/shell/entities";
import { ConnectPage } from "@/core/shell/connect";
import { LegacyRedirect, OrgOverview, ProjectOverview, RootRedirect } from "@/core/shell/pages";
import { RouteError } from "@/core/shell/route-error";
import { RequireUser, SessionRoot } from "@/core/shell/session";
import { OrgScope } from "@/core/shell/tenant";
import { modules } from "@/modules";

// Every rax link (ButtonLink, Menu items, Card, the shell) navigates through the router.
// Downloads (API exports) are plain anchors: the router's Link would navigate inside the SPA instead.
const routerLink: LinkRender = ({ href, ...p }) => (p.download !== undefined ? <a href={href} {...p} /> : <Link to={href} {...p} />);

function RouterLinks() {
  return (
    <LinkProvider render={routerLink}>
      <Outlet />
    </LinkProvider>
  );
}

export const routes: RouteObject[] = [
  {
    element: <RouterLinks />,
    // Catches every route error, including lazy chunks of an older build (reloads once).
    errorElement: <RouteError />,
    children: [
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
                  { path: "connect", element: <ConnectPage /> },
                  // Product views are org-wide; the project filter is the ?project= query parameter.
                  ...modules.map((m) => ({ path: m.id, children: m.routes })),
                  // Entities spanning modules (ModuleDef.entities); "ip" and "user" are reserved project slugs.
                  { path: "ip/:ip", element: <IpPage /> },
                  { path: "user/:user", element: <UserPage /> },
                  {
                    path: ":project",
                    children: [
                      { path: "settings", children: projectSettingsRoutes },
                      { index: true, element: <ProjectOverview /> },
                      // Links of the project-first model (/:org/:project/<module>/...) keep working.
                      { path: "*", element: <LegacyRedirect /> },
                    ],
                  },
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
