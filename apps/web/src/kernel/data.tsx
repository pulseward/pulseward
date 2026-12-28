// SPDX-License-Identifier: AGPL-3.0-only

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Panel } from "@a31labs/rax/panel";
import { Spinner } from "@a31labs/rax/spinner";
import { Skeleton } from "@a31labs/rax/skeleton";
import { api, ApiError } from "./api";

/** GET path (null = skip). Keeps the last data while reloading, and with the error when a reload of the same path fails (polling survives a blip). */
export function useApi<T>(path: string | null) {
  const [state, setState] = useState<{ key: string; data?: T; error?: Error }>();
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!path) return;
    const ac = new AbortController();
    api<T>(path, { signal: ac.signal }).then(
      (data) => {
        if (!ac.signal.aborted) setState({ key: path, data });
      },
      (error: Error) => {
        if (!ac.signal.aborted) setState((s) => ({ key: path, error, data: s?.key === path ? s.data : undefined }));
      },
    );
    return () => ac.abort();
  }, [path, n]);
  const current = state?.key === path ? state : undefined;
  const reload = useCallback(() => setN((x) => x + 1), []); // stable: memoized children may take it as a prop
  return {
    data: current?.data,
    /** The last data, also while the next path loads (charts do not flicker). */
    stale: state?.data,
    error: current?.error,
    state: (current?.error ? "error" : current?.data ? "ready" : "loading") as "ready" | "loading" | "error",
    reload,
  };
}

/**
 * Calls `reload` every `ms` while the tab is visible, and at once when it comes back after a missed
 * tick (live status: monitors, overview figures). Pair it with `useApi().reload`, which keeps the data on a failed reload.
 */
export function usePoll(reload: () => void, ms = 15000) {
  const latest = useRef(reload);
  useEffect(() => {
    latest.current = reload;
  });
  useEffect(() => {
    let missed = false;
    const t = setInterval(() => {
      if (document.visibilityState === "visible") latest.current();
      else missed = true;
    }, ms);
    const onVisible = () => {
      if (document.visibilityState === "visible" && missed) {
        missed = false;
        latest.current();
      }
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      clearInterval(t);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [ms]);
}

/**
 * A keyset-paginated list (`{<key>: T[], nextCursor}`) with "Load more"; pages reset when `path`
 * changes. `cursor` names other layouts, e.g. the audit log's `{next}` answered by `?before=`.
 */
export function useCursorList<T>(path: string | null, key: string, cursor = { next: "nextCursor", param: "cursor" }) {
  type Page = Record<string, unknown>;
  const first = useApi<Page>(path);
  const [more, setMore] = useState<{ for: Page; rows: T[]; next: string | null } | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<{ for: Page; message: string }>();
  const base = first.data;
  // Later pages belong to the first page they continue: those of older filters or from before a reload are dropped, also when they arrive late.
  const extra = more && more.for === base ? more : null;
  // Stable identity between renders: DataTable (TanStack) rebuilds its row models whenever `rows` changes.
  const firstRows = first.data?.[key] as T[] | undefined;
  const rows = useMemo(() => [...(firstRows ?? []), ...(extra?.rows ?? [])], [firstRows, extra]);
  const next = extra ? extra.next : ((first.data?.[cursor.next] as string | null | undefined) ?? null);
  const loadMore = async () => {
    if (!next || !path || !base) return;
    setLoading(true);
    setError(undefined);
    try {
      const page = await api<Page>(`${path}${path.includes("?") ? "&" : "?"}${cursor.param}=${encodeURIComponent(next)}`);
      setMore({ for: base, rows: [...(extra?.rows ?? []), ...((page[key] as T[]) ?? [])], next: (page[cursor.next] as string | null) ?? null });
    } catch (e) {
      setError({ for: base, message: (e as Error).message });
    } finally {
      setLoading(false);
    }
  };
  // A reload starts over from the first page, so rows of later pages never stay stale or show twice.
  const reload = () => {
    setMore(null);
    first.reload();
  };
  return { ...first, reload, rows, next, loadMore, loadingMore: loading, moreError: error && error.for === base ? error.message : undefined };
}

/**
 * "Load more" below a cursor list sorted in the browser, with its error. Server-sorted DataTables
 * (`manual`) take `{onLoadMore, hasMore, loadingMore}` in `manual` instead and show `moreError` themselves.
 */
export function LoadMore({ list }: { list: { next: string | null; loadMore: () => Promise<void>; loadingMore: boolean; moreError?: string } }) {
  return (
    <>
      {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
      {list.next && (
        <div className="flex flex-wrap items-center gap-3">
          <Button onClick={() => void list.loadMore()} loading={list.loadingMore}>
            Load more
          </Button>
          <span className="text-sm text-ink-2">Column sorting applies to the loaded rows.</span>
        </div>
      )}
    </>
  );
}

/** A failed load (not a 404) with a retry button. */
export function LoadError({ title, error, retry }: { title: string; error: Error; retry: () => void }) {
  return (
    <Alert tone="danger" title={title}>
      {error.message}{" "}
      <Button size="sm" onClick={retry}>
        Retry
      </Button>
    </Alert>
  );
}

/** Placeholder rows while a list that is not a DataTable (log or event rows) loads. */
export function ListSkeleton({ rows = 3 }: { rows?: number }) {
  return (
    <div className="flex flex-col gap-2 p-4" aria-label="Loading">
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} width="100%" />
      ))}
    </div>
  );
}

/** Anything thrown as an ApiError: a failed fetch (TypeError) reads "Could not reach the server.". */
const toApiError = (e: unknown) =>
  e instanceof ApiError ? e : new ApiError(0, "network", e instanceof TypeError ? "Could not reach the server." : e instanceof Error ? e.message : String(e));

/**
 * Runs a form or button action: `busy` while it runs, the error kept for display. `field(name)` or
 * `fields` go next to inputs (rax Field), `message` (only when no field carries the error) into an Alert.
 * Several buttons share one action through `run(fn, key)`: `running` names the one in flight.
 */
export function useAction() {
  const [running, setRunning] = useState<string | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const run = async (fn: () => Promise<unknown>, key = "run") => {
    setRunning(key);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(toApiError(e));
    } finally {
      setRunning(null);
    }
  };
  const fields = error?.fields ?? {};
  return {
    run,
    busy: running !== null,
    running,
    error,
    fields,
    field: (name: string): string | undefined => fields[name],
    message: error && Object.keys(fields).length === 0 ? error.message : undefined,
    reset: () => setError(null),
  };
}

/**
 * What a detail page shows instead of its content: "<What> not found" (404, with a way back), a
 * failed load with Retry, or a spinner; null once `res` has data. The page header stays.
 * `what` names the entity in lower case ("finding"), `description` explains a 404.
 */
export function DetailFallback({
  res,
  header,
  what,
  description,
  back,
}: {
  res: { data?: unknown; error?: Error; reload: () => void };
  header: ReactNode;
  what: string;
  description: string;
  back: { label: string; href: string };
}) {
  if (res.data) return null;
  const body =
    res.error instanceof ApiError && res.error.status === 404 ? (
      <Panel>
        <EmptyState
          title={`${what.charAt(0).toUpperCase()}${what.slice(1)} not found`}
          description={description}
          action={
            <ButtonLink href={back.href} variant="primary">
              {back.label}
            </ButtonLink>
          }
        />
      </Panel>
    ) : res.error ? (
      <LoadError title={`Could not load the ${what}`} error={res.error} retry={res.reload} />
    ) : (
      <div className="grid place-items-center py-16">
        <Spinner />
      </div>
    );
  return (
    <div className="flex flex-col gap-6">
      {header}
      {body}
    </div>
  );
}
