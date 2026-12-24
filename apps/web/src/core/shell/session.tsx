// SPDX-License-Identifier: AGPL-3.0-only

import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { Navigate, Outlet, useLocation } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Spinner } from "@a31labs/rax/spinner";
import { api, onSignedOut } from "@/kernel/api";
import { SessionCtx, useSession, type Session } from "@/kernel/context";
import { renewPush } from "@/kernel/push";
import { guardRedirect } from "./routing";

type Loaded = Omit<Session, "refresh">;

const load = () => api<Loaded>("/api/v1/auth/session").catch(() => "error" as const);

/** Root route: loads GET /api/v1/auth/session and provides SessionCtx to every page. */
export function SessionRoot() {
  const [state, setState] = useState<Loaded | "loading" | "error">("loading");
  const refresh = useCallback(() => load().then(setState), []);
  useEffect(() => {
    load().then(setState);
    // The session ended while a page is open: reload it, and RequireUser leads to sign-in and back. A failed reload keeps the page.
    return onSignedOut(() => void load().then((s) => s !== "error" && setState(s)));
  }, []);
  const value = useMemo(() => (typeof state === "object" ? { ...state, refresh } : null), [state, refresh]);

  if (state === "loading") return <Centered><Spinner /></Centered>;
  if (state === "error" || !value)
    return (
      <Centered>
        <Alert tone="danger" title="Cannot reach the server">
          <div className="flex flex-col items-start gap-3">
            Check your connection and try again.
            <Button onClick={() => { setState("loading"); void refresh(); }}>Try again</Button>
          </div>
        </Alert>
      </Centered>
    );
  return <SessionCtx value={value}><Outlet /></SessionCtx>;
}

/** Layout route for signed-in pages: sends visitors to setup or sign-in. */
export function RequireUser() {
  const session = useSession();
  const { pathname, search } = useLocation();
  const to = guardRedirect(session, pathname, search);
  const userId = session.user?.id;
  useEffect(() => {
    if (userId) void renewPush();
  }, [userId]);
  return to ? <Navigate to={to} replace /> : <Outlet />;
}

function Centered({ children }: { children: ReactNode }) {
  return <div className="grid min-h-dvh place-items-center bg-bg p-4">{children}</div>;
}
