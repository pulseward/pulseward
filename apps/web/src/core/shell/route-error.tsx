// SPDX-License-Identifier: AGPL-3.0-only

// Owned by the shell area: the router's error element for every route.
import { useEffect } from "react";
import { isRouteErrorResponse, useRouteError } from "react-router";
import { Button } from "@a31labs/rax/button";
import { EmptyState } from "@a31labs/rax/empty-state";

const RELOAD_KEY = "pulseward.stale-chunk-reload";
const RELOAD_GUARD_MS = 10_000;

// A lazy route's chunk from an older build is gone after a deploy (the server answers 404).
// Messages per engine: Chromium, Firefox, Safari.
export function isStaleChunk(error: unknown): boolean {
  return (
    error instanceof Error &&
    /dynamically imported module|Importing a module script failed/i.test(error.message)
  );
}

// True at most once per RELOAD_GUARD_MS, so a chunk that is still missing after the reload
// shows the fallback instead of looping. False without sessionStorage (same reason).
export function claimReload(now = Date.now()): boolean {
  try {
    const last = Number(sessionStorage.getItem(RELOAD_KEY));
    if (now - last < RELOAD_GUARD_MS) return false;
    sessionStorage.setItem(RELOAD_KEY, String(now));
    return true;
  } catch {
    return false;
  }
}

export function RouteError() {
  const error = useRouteError();
  const stale = isStaleChunk(error);

  useEffect(() => {
    if (stale && claimReload()) window.location.reload();
  }, [stale]);

  const reload = <Button onClick={() => window.location.reload()}>Reload</Button>;
  return (
    <div className="flex min-h-screen items-center justify-center p-4">
      {stale ? (
        <EmptyState
          title="A new version is available"
          description="Pulseward was updated since this page was opened. Reload to continue."
          action={reload}
        />
      ) : isRouteErrorResponse(error) && error.status === 404 ? (
        <EmptyState title="Page not found" description="This address does not exist." />
      ) : (
        <EmptyState
          title="Something went wrong"
          description={error instanceof Error ? error.message : "An unexpected error occurred."}
          action={reload}
        />
      )}
    </div>
  );
}
