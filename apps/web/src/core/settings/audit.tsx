import { useEffect, useState } from "react";
import { Button } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { api, orgPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { ErrorAlert, useApi, type AuditEvent, type Member } from "./lib";

type Page = { events: AuditEvent[]; next: string | null };
const ANY = "*";

/** Org audit log: action prefix and actor filters, keyset pagination with "Load more". */
export function AuditPage() {
  const { org, can } = useTenant();
  const base = orgPath(org.slug);
  const [action, setAction] = useState("");
  const [debounced, setDebounced] = useState("");
  const [actor, setActor] = useState(ANY);
  const [more, setMore] = useState<{ events: AuditEvent[]; next: string | null } | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [moreError, setMoreError] = useState<string>();
  const members = useApi<{ members: Member[] }>(can("tenancy.members.view") ? `${base}/members` : null);

  useEffect(() => {
    const t = setTimeout(() => setDebounced(action.trim()), 300);
    return () => clearTimeout(t);
  }, [action]);

  const query = (before?: string) => {
    const q = new URLSearchParams({ limit: "50" });
    if (debounced) q.set("action", debounced);
    if (actor !== ANY) q.set("actor", actor);
    if (before) q.set("before", before);
    return `${base}/audit?${q}`;
  };
  const first = useApi<Page>(query());
  const firstPath = query();
  const [moreFor, setMoreFor] = useState(firstPath);
  if (moreFor !== firstPath) {
    // Filters changed: drop pages loaded for the old filters.
    setMoreFor(firstPath);
    setMore(null);
  }

  const events = [...(first.data?.events ?? []), ...(more?.events ?? [])];
  const next = more ? more.next : (first.data?.next ?? null);

  const loadMore = async () => {
    if (!next) return;
    setLoadingMore(true);
    setMoreError(undefined);
    try {
      const page = await api<Page>(query(next));
      setMore({ events: [...(more?.events ?? []), ...page.events], next: page.next });
    } catch (e) {
      setMoreError((e as Error).message);
    } finally {
      setLoadingMore(false);
    }
  };

  const columns: Column<AuditEvent>[] = [
    { id: "time", header: "Time", cell: (e) => <RelativeTime date={e.createdAt} /> },
    {
      id: "actor",
      header: "Actor",
      cell: (e) => (e.actor.type === "user" ? e.actor.name || e.actor.id : e.actor.type === "key" ? "API key" : "System"),
    },
    { id: "action", header: "Action", cell: (e) => <code className="font-mono">{e.action}</code> },
    {
      id: "details",
      header: "Details",
      cell: (e) => {
        const meta = Object.entries(e.meta ?? {})
          .map(([k, v]) => `${k}: ${typeof v === "string" ? v : JSON.stringify(v)}`)
          .join(", ");
        return <span className="text-ink-2">{[e.targetType && `${e.targetType} ${e.targetId}`, meta].filter(Boolean).join(" · ")}</span>;
      },
    },
    { id: "ip", header: "IP", cell: (e) => e.ip || null, hideable: true },
  ];

  const actors = [
    { value: ANY, label: "Anyone" },
    ...(members.data?.members ?? []).map((m) => ({ value: m.userId, label: m.name || m.email })),
  ];

  return (
    <div className="flex flex-col gap-4">
      <FilterBar query={action} onQueryChange={setAction} placeholder="Filter by action, e.g. tenancy.member">
        {members.data && (
          <div className="w-full sm:w-56">
            <Select aria-label="Actor" value={actor} onValueChange={setActor} items={actors} />
          </div>
        )}
      </FilterBar>
      <DataTable
        label="Audit entries"
        rows={events}
        columns={columns}
        getRowId={(e) => e.id}
        state={first.state}
        error={first.error?.message}
        onRetry={first.reload}
        pageSize={1000}
        empty={{ title: "No events", description: "Changes to the organization show up here." }}
      />
      <ErrorAlert message={moreError} />
      {next && (
        <div>
          <Button onClick={() => void loadMore()} loading={loadingMore}>
            Load more
          </Button>
        </div>
      )}
    </div>
  );
}
