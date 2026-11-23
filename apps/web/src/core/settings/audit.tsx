import { useEffect, useState } from "react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Link, useNavigate, useSearchParams } from "react-router";
import { Download, X } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Drawer } from "@a31labs/rax/drawer";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Input } from "@a31labs/rax/input";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { api, orgPath } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { entityHref } from "@/kernel/module";
import { CopyForAI, md } from "@/kernel/copy-for-ai";
import { useTenant } from "@/kernel/context";
import { ErrorAlert, useApi, type AuditEvent, type Member } from "./lib";

type Page = { events: AuditEvent[]; next: string | null };
const ANY = "*";

/** Filter keys kept in the URL; the same names as the API's query parameters (dates as YYYY-MM-DD). */
const FILTERS = ["action", "actor", "target", "from", "to"] as const;
/** Columns the API sorts by (`sort`, with `order`); the list pages by cursor, so sorting happens on the server. */
const SORTS = ["time", "action", "ip"];

/** Local midnight of a YYYY-MM-DD date, or null. */
function plainDate(s: string | null): Date | null {
  const m = s?.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  return m ? new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : null;
}

/** API query for the URL filters: plain dates become instants in the viewer's zone, `to` inclusive. */
export function auditQuery(params: URLSearchParams): URLSearchParams {
  const q = new URLSearchParams();
  for (const k of ["action", "actor", "target", "sort", "order"] as const) {
    const v = params.get(k)?.trim();
    if (v) q.set(k, v);
  }
  const from = plainDate(params.get("from"));
  const to = plainDate(params.get("to"));
  if (from) q.set("from", from.toISOString());
  if (to) q.set("to", new Date(to.getFullYear(), to.getMonth(), to.getDate() + 1).toISOString());
  return q;
}

export const actorLabel = (e: AuditEvent) =>
  e.actor.type === "user"
    ? e.actor.name || e.actor.id
    : e.actor.type === "key"
      ? "API key"
      : e.action === "auth.user.sign_in_failed"
        ? "Unknown"
        : "System";

/** Markdown for "Copy for AI": the entry with its context and a request for analysis. */
export function auditEntryText(e: AuditEvent, orgName: string): string {
  return md.join(
    md.heading(1, `Audit log entry: ${e.action}`),
    `An entry from the audit log of the Pulseward organization "${orgName}". Pulseward records every security-relevant change (sign-ins, two-factor changes, roles and permissions, API keys, settings, deletions).`,
    md.kv([
      ["Time (UTC)", new Date(e.createdAt).toISOString()],
      ["Action", e.action],
      ["Actor", `${actorLabel(e)} (${e.actor.type}${e.actor.id ? ` ${e.actor.id}` : ""})`],
      ["Actor email", e.actor.email],
      ["Target", e.targetType ? `${e.targetType} ${e.targetId}` : ""],
      ["Project ID", e.projectId],
      ["IP", e.ip],
      ["User agent", e.userAgent],
      ["Entry ID", e.id],
    ]),
    md.heading(2, "Details"),
    md.code(JSON.stringify(e.meta ?? {}, null, 2), "json"),
    md.heading(2, "Request"),
    "Explain what happened in plain words, whether it looks expected or suspicious (and why), and what I should check or do next.",
  );
}

/** Org audit log: filters in the URL, keyset pagination, export, and a detail drawer (?entry=<id>). */
export function AuditPage() {
  const { org, can } = useTenant();
  const navigate = useNavigate();
  const base = orgPath(org.slug);
  const [params, setParams] = useSearchParams();
  const [action, setAction] = useState(params.get("action") ?? "");
  const [more, setMore] = useState<Page | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [moreError, setMoreError] = useState<string>();
  const members = useApi<{ members: Member[] }>(can("tenancy.members.view") ? `${base}/members` : null);

  const update = (fn: (n: URLSearchParams) => void) =>
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        fn(n);
        return n;
      },
      { replace: true },
    );
  const setFilter = (k: string, v: string | null) =>
    update((n) => {
      if (v) n.set(k, v);
      else n.delete(k);
      n.delete("entry");
    });

  // The text box writes to the URL after a pause; the URL wins when it changes from outside (links, back).
  const urlAction = params.get("action") ?? "";
  const [synced, setSynced] = useState(urlAction);
  if (synced !== urlAction) {
    setSynced(urlAction);
    setAction(urlAction);
  }
  useEffect(() => {
    if (action.trim() === urlAction) return;
    const t = setTimeout(() => setFilter("action", action.trim() || null), 300);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [action, urlAction]);

  const filterQuery = auditQuery(params).toString();
  const path = (extra: Record<string, string>) => {
    const q = new URLSearchParams(filterQuery);
    for (const [k, v] of Object.entries(extra)) q.set(k, v);
    return `${base}/audit?${q}`;
  };
  const firstPath = path({ limit: "50" });
  const first = useApi<Page>(firstPath);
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
      const page = await api<Page>(path({ limit: "50", before: next }));
      setMore({ events: [...(more?.events ?? []), ...page.events], next: page.next });
    } catch (e) {
      setMoreError((e as Error).message);
    } finally {
      setLoadingMore(false);
    }
  };

  /** Link to the list filtered by k=v (closes the drawer). */
  const href = (k: string, v: string) => {
    const n = new URLSearchParams(params);
    n.set(k, v);
    n.delete("entry");
    return `?${n}`;
  };
  const entryHref = (e: AuditEvent) => {
    const n = new URLSearchParams(params);
    n.set("entry", e.id);
    return `?${n}`;
  };

  const sort = params.get("sort") ?? "time";
  const columns: Column<AuditEvent>[] = [
    { id: "time", header: "Time", cell: (e) => <RelativeTime date={e.createdAt} />, sortValue: (e) => e.createdAt, firstSort: "desc" },
    {
      id: "actor",
      header: "Actor",
      hideable: true,
      cell: (e) =>
        e.actor.type === "user" && e.actor.id ? (
          <Link className="text-accent-text hover:underline" to={href("actor", e.actor.id)} onClick={(ev) => ev.stopPropagation()}>
            {actorLabel(e)}
          </Link>
        ) : (
          actorLabel(e)
        ),
    },
    { id: "action", header: "Action", cell: (e) => <code className="font-mono">{e.action}</code>, sortValue: (e) => e.action, hideable: true },
    {
      id: "details",
      header: "Details",
      hideable: true,
      wrap: true,
      cell: (e) => {
        const meta = Object.entries(e.meta ?? {})
          .map(([k, v]) => `${k}: ${typeof v === "string" ? v : JSON.stringify(v)}`)
          .join(", ");
        return <span className="text-ink-2">{[e.targetType && `${e.targetType} ${e.targetId}`, meta].filter(Boolean).join(" · ")}</span>;
      },
    },
    { id: "ip", header: "IP", cell: (e) => e.ip && <Copyable value={e.ip} what="IP" mono display={<Link className="text-accent-text hover:underline" to={entityHref(org.slug, "ip", e.ip)}>{e.ip}</Link>} />, sortValue: (e) => e.ip, hideable: true },
  ];

  const actors = [
    { value: ANY, label: "Anyone" },
    ...(members.data?.members ?? []).map((m) => ({ value: m.userId, label: m.name || m.email })),
  ];
  const exportHref = (format: string) => {
    const q = new URLSearchParams(filterQuery);
    q.set("format", format);
    return `${base}/audit/export?${q}`;
  };
  const target = params.get("target");
  const hasFilters = FILTERS.some((k) => params.get(k));

  return (
    <div className="flex flex-col gap-4">
      <FilterBar query={action} onQueryChange={setAction} placeholder="Filter by action, e.g. tenancy.member">
        {members.data && (
          <div className="w-full sm:w-48">
            <Select aria-label="Actor" value={params.get("actor") ?? ANY} onValueChange={(v) => setFilter("actor", v === ANY ? null : v)} items={actors} />
          </div>
        )}
        <div className="flex w-full items-center gap-2 sm:w-auto">
          <Input type="date" aria-label="From" className="min-w-0 flex-1 sm:w-36 sm:flex-none" value={params.get("from") ?? ""} max={params.get("to") ?? undefined} onChange={(e) => setFilter("from", e.target.value || null)} />
          <span className="text-ink-3">to</span>
          <Input type="date" aria-label="To" className="min-w-0 flex-1 sm:w-36 sm:flex-none" value={params.get("to") ?? ""} min={params.get("from") ?? undefined} onChange={(e) => setFilter("to", e.target.value || null)} />
        </div>
        {target && (
          <Button size="sm" onClick={() => setFilter("target", null)} aria-label="Remove target filter">
            Target: <span className="max-w-40 truncate font-mono">{target}</span> <X aria-hidden size={14} />
          </Button>
        )}
        {hasFilters && (
          <Button size="sm" variant="ghost" onClick={() => setParams({}, { replace: true })}>
            Clear filters
          </Button>
        )}
        <div className="flex items-center gap-2 sm:ml-auto">
          <ButtonLink size="sm" href={exportHref("csv")} download aria-label="Export CSV">
            <Download aria-hidden size={14} /> CSV
          </ButtonLink>
          <ButtonLink size="sm" href={exportHref("json")} download aria-label="Export JSON">
            <Download aria-hidden size={14} /> JSON
          </ButtonLink>
        </div>
      </FilterBar>
      <DataTable
        label="Audit entries"
        rows={events}
        columns={columns}
        getRowId={(e) => e.id}
        manual={{
          sort: SORTS.includes(sort) ? { id: sort, desc: params.get("order") !== "asc" } : null,
          onSortChange: (s) =>
            update((n) => {
              if (!s || s.id === "time") n.delete("sort");
              else n.set("sort", s.id);
              if (s && !s.desc) n.set("order", "asc");
              else n.delete("order");
            }),
          page: 0,
          pageCount: 1,
          onPageChange: () => {},
          total: events.length,
        }}
        state={first.state}
        error={first.error?.message}
        onRetry={first.reload}
        pageSize={1000}
        rowHref={entryHref}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No entries", description: hasFilters ? "No entries match these filters." : "Changes to the organization show up here." }}
      />
      <ErrorAlert message={moreError} />
      {next && (
        <div>
          <Button onClick={() => void loadMore()} loading={loadingMore}>
            Load more
          </Button>
        </div>
      )}
      <EntryDrawer
        id={params.get("entry")}
        loaded={first.state === "ready" ? events : null}
        base={base}
        orgName={org.name}
        filterHref={href}
        onClose={() => update((n) => n.delete("entry"))}
      />
    </div>
  );
}

/** Detail of one entry; loads it by ID when it is not on the loaded pages (a shared link). */
function EntryDrawer({
  id,
  loaded,
  base,
  orgName,
  filterHref,
  onClose,
}: {
  id: string | null;
  /** null while the first page loads. */
  loaded: AuditEvent[] | null;
  base: string;
  orgName: string;
  filterHref: (k: string, v: string) => string;
  onClose: () => void;
}) {
  const { org } = useTenant();
  const orgSlug = org.slug;
  const inList = id ? loaded?.find((e) => e.id === id) : undefined;
  const res = useApi<Page>(id && loaded && !inList ? `${base}/audit?id=${encodeURIComponent(id)}&limit=1` : null);
  const e = inList ?? res.data?.events[0];
  return (
    <Drawer
      size="lg"
      open={id !== null}
      onOpenChange={(o) => !o && onClose()}
      title={e ? e.action : "Audit entry"}
      description={e ? new Date(e.createdAt).toLocaleString() : undefined}
      footer={e && <CopyForAI getText={() => auditEntryText(e, orgName)} />}
    >
      {!e && res.state === "error" && <ErrorAlert message={res.error?.message} />}
      {!e && res.state === "ready" && <ErrorAlert message="This entry does not exist or is outside the retention period." />}
      {e && (
        <div className="flex flex-col gap-4">
          <KeyValueList
            items={[
              { key: "Action", value: <Link className="text-accent-text hover:underline" to={filterHref("action", e.action)}>{e.action}</Link>, mono: true },
              {
                key: "Actor",
                value:
                  e.actor.type === "user" && e.actor.id ? (
                    <span className="flex flex-col">
                      <Link className="text-accent-text hover:underline" to={filterHref("actor", e.actor.id)}>{actorLabel(e)}</Link>
                      {e.actor.email && <Copyable value={e.actor.email} what="email" />}
                      <Copyable value={e.actor.id} what="user ID" mono />
                    </span>
                  ) : (
                    <span>
                      {actorLabel(e)} {e.actor.id && <Copyable value={e.actor.id} what="actor ID" mono />}
                    </span>
                  ),
              },
              ...(e.targetType
                ? [
                    {
                      key: "Target",
                      value: (
                        <span className="flex flex-col">
                          <span>{e.targetType}</span>
                          {e.targetId && (
                            <Copyable value={e.targetId} what="target ID" mono display={<Link className="text-accent-text hover:underline" to={filterHref("target", e.targetId)}>{e.targetId}</Link>} />
                          )}
                        </span>
                      ),
                    },
                  ]
                : []),
              ...(e.projectId ? [{ key: "Project ID", value: <Copyable value={e.projectId} what="project ID" mono /> }] : []),
              ...(e.ip ? [{ key: "IP", value: <Copyable value={e.ip} what="IP" mono display={<Link className="text-accent-text hover:underline" to={entityHref(orgSlug, "ip", e.ip)}>{e.ip}</Link>} /> }] : []),
              ...(e.userAgent ? [{ key: "User agent", value: e.userAgent }] : []),
              { key: "Entry ID", value: <Copyable value={e.id} what="entry ID" mono /> },
            ]}
          />
          <CodeBlock title="Details" language="json" wrap code={JSON.stringify(e.meta ?? {}, null, 2)} />
        </div>
      )}
    </Drawer>
  );
}
