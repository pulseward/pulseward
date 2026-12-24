// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { Siren } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { useToast } from "@a31labs/rax/toast";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Timeline } from "@a31labs/rax/timeline";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { useDebouncedParam } from "@/kernel/url-state";
import { Copyable } from "@/kernel/copy";
import { withProjectColumn } from "@/kernel/project-column";
import { CommentsPanel, type Comment } from "@/kernel/comments";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { AiActions } from "@/kernel/ai-actions";
import { incidentMarkdown, incidentsMarkdown } from "./ai";
import { fmtDuration, StatusBadge, textLink, useApi, usePoll, useUptime } from "./lib";
import { api, ApiError } from "@/kernel/api";
import { personName } from "@/kernel/format";
import { DetailFallback, LoadMore, useCursorList } from "@/kernel/data";
import type { Incident, TimelineEntry } from "./types";

const ACKS = [
  { value: "all", label: "Any" },
  { value: "false", label: "Not acknowledged" },
  { value: "true", label: "Acknowledged" },
];

const STATUSES = [
  { value: "open", label: "Open" },
  { value: "resolved", label: "Resolved" },
  { value: "all", label: "All" },
];

export function IncidentsPage() {
  const u = useUptime();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const status = params.get("status") ?? "all";
  const mine = params.get("assignee") === "me";
  const ack = ACKS.find((a) => a.value === params.get("ack"))?.value ?? "all";
  const [query, setQuery, applied] = useDebouncedParam("q");
  const res = useCursorList<Incident>(u.api("/incidents", { status: status === "all" ? null : status, assignee: mine ? "me" : null, ack: ack === "all" ? null : ack }), "incidents", {
    next: "nextCursor",
    param: "before",
  });
  const open = (res.data as { open?: number } | undefined)?.open ?? 0;
  // Polling restarts from the first page: not while older pages are loaded.
  usePoll(() => res.rows.length <= 200 && res.reload());
  const columns: Column<Incident>[] = withProjectColumn(!u.project, [
    {
      id: "monitor",
      header: "Monitor",
      sortValue: (i) => i.monitorName,
      cell: (i) => (
        <span className="flex max-w-56 min-w-0 flex-col">
          <span className="truncate" title={i.monitorName}>{i.monitorName}</span>
        </span>
      ),
    },
    ...incidentColumns,
  ]);
  // The rows the search shows (DataTable's default globalFilter: any column's sortValue contains it), for Copy for AI.
  const shown = (list: Incident[]) => (applied ? list.filter((r) => columns.some((c) => String(c.sortValue?.(r) ?? "").toLowerCase().includes(applied.toLowerCase()))) : list);
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Siren />}
        title="Incidents"
        actions={
          <>
            <AiActions org={u.org.slug} prompt="analyze" />
            <CopyForAI
              getText={() =>
                incidentsMarkdown(
                  shown(res.rows),
                  [u.project ? `project ${u.project.slug}` : "all projects", `status ${status}`, mine && "assigned to me", ack !== "all" && `acknowledged ${ack}`, applied && `search "${applied}"`].filter(Boolean).join(", "),
                )
              }
            />
          </>
        }
      />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="Search monitors" active={[status !== "all", mine, ack !== "all"].filter(Boolean).length}>
        <SegmentedControl
          label="Status"
          value={status}
          onValueChange={(v) =>
            setParams((p) => {
              if (v === "all") p.delete("status");
              else p.set("status", v);
              return p;
            })
          }
          items={STATUSES}
        />
        <SegmentedControl
          label="Assignee"
          value={mine ? "me" : "all"}
          onValueChange={(v) =>
            setParams((p) => {
              if (v === "me") p.set("assignee", "me");
              else p.delete("assignee");
              return p;
            })
          }
          items={[
            { value: "all", label: "Anyone" },
            { value: "me", label: "Assigned to me" },
          ]}
        />
        <SegmentedControl
          label="Acknowledged"
          value={ack}
          onValueChange={(v) =>
            setParams((p) => {
              if (v === "all") p.delete("ack");
              else p.set("ack", v);
              return p;
            })
          }
          items={ACKS}
        />
        {open > 0 && status !== "open" && (
          <Link to={u.href("/incidents", { status: "open" })} className={textLink}>
            {open} open
          </Link>
        )}
      </FilterBar>
      <DataTable
        label="Incidents"
        rows={res.rows}
        columns={columns}
        getRowId={(i) => i.id}
        globalFilter={applied}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={50}
        rowHref={(i) => u.href(`/incidents/${i.shortId}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{
          title: status === "open" ? "No open incidents" : "No incidents",
          description: "An incident opens when a monitor goes down or degraded and closes when it recovers.",
        }}
      />
      <LoadMore list={res} />
    </div>
  );
}

const TONE: Record<string, "danger" | "warn" | "ok" | "info" | "neutral"> = { down: "danger", degraded: "warn", up: "ok", sent: "info", failed: "danger", pending: "neutral" };

export function IncidentPage() {
  const u = useUptime();
  const toast = useToast();
  const [busy, setBusy] = useState("");
  const id = useParams().id || null; // UUID or short ID (WEB-INC-7): the server resolves both
  const res = useApi<{ incident: Incident; timeline: TimelineEntry[] }>(id && u.api(`/incidents/${encodeURIComponent(id)}`));
  // Assigning is display only ("I'm on it"); acknowledging stops the reminders until it is resolved.
  const update = async (key: string, body: { assignee: string } | { acknowledged: boolean }) => {
    setBusy(key);
    try {
      await api(`${u.apiBase}/incidents/${res.data!.incident.id}`, { method: "PATCH", body });
      res.reload();
    } catch (e) {
      toast.show({ title: "Could not update the incident", description: (e as Error).message, tone: "danger" });
    } finally {
      setBusy("");
    }
  };
  if (!res.data)
    return (
      <DetailFallback
        res={id ? res : { error: new ApiError(404, "not_found", "Not found"), reload: res.reload }}
        header={<PageHeader icon={<Siren />} title="Incident" />}
        what="incident"
        description="It may belong to a deleted monitor or a project you cannot see."
        back={{ label: "Back to incidents", href: u.href("/incidents") }}
      />
    );
  const i = res.data?.incident;
  const tl = res.data?.timeline ?? [];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Siren />}
        title={i ? `${i.monitorName} ${i.kind}` : "Incident"}
        breadcrumbs={[{ label: "Incidents", href: u.href("/incidents") }, { label: i?.shortId ?? "…" }]}
        actions={
          i && (
            <div className="flex flex-wrap gap-2">
              {u.canIn(i.project, "uptime.incidents.manage") && (
                <>
                  {!i.resolvedAt && !i.acknowledgedAt && (
                    <Button loading={busy === "ack"} onClick={() => void update("ack", { acknowledged: true })}>
                      Acknowledge
                    </Button>
                  )}
                  {!i.resolvedAt && i.acknowledgedAt && (
                    <Button variant="ghost" loading={busy === "unack"} onClick={() => void update("unack", { acknowledged: false })}>
                      Unacknowledge
                    </Button>
                  )}
                  {!i.resolvedAt && (
                    <Button loading={busy === "me"} onClick={() => void update("me", { assignee: "me" })}>
                      Assign to me
                    </Button>
                  )}
                  {!i.resolvedAt && i.assignee && (
                    <Button variant="ghost" loading={busy === "un"} onClick={() => void update("un", { assignee: "" })}>
                      Unassign
                    </Button>
                  )}
                </>
              )}
              <AiActions org={u.org.slug} prompt="fix" target={`incident:${i.id}`} alternate />
              <CopyForAI
                getText={async () => {
                  const comments = await api<{ comments: Comment[] }>(`${u.apiBase}/incidents/${i.id}/comments`).then((c) => c.comments, () => undefined);
                  return incidentMarkdown(i, tl, comments);
                }}
              />
            </div>
          )
        }
      />
      {i && (
        <>
          <Panel>
            <KeyValueList
              items={[
                { key: "Status", value: <StatusBadge status={i.resolvedAt ? "up" : i.kind} /> },
                {
                  key: "Monitor",
                  value: (
                    <Link to={u.href(`/monitors/${i.monitorId}`)} className={textLink}>
                      {i.monitorName}
                    </Link>
                  ),
                },
                { key: "Cause", value: <span className="whitespace-pre-line">{i.cause}</span> },
                { key: "Started", value: <RelativeTime date={i.startedAt} /> },
                { key: "Resolved", value: i.resolvedAt ? <RelativeTime date={i.resolvedAt} /> : "Ongoing" },
                { key: "Duration", value: fmtDuration(i.durationSeconds) },
                { key: "Assignee", value: personName(i.assignee) },
                {
                  key: "Acknowledged",
                  value: i.acknowledgedAt ? (
                    <span className="flex flex-wrap items-center gap-2">
                      <RelativeTime date={i.acknowledgedAt} />
                      {i.acknowledgedBy && <span>by {personName(i.acknowledgedBy)}</span>}
                      {!i.resolvedAt && <span className="text-ink-2">Reminders stopped</span>}
                    </span>
                  ) : (
                    "No"
                  ),
                },
                { key: "Incident ID", value: <Copyable value={i.shortId} what="incident ID" mono /> },
              ]}
            />
          </Panel>
          <Panel title="Timeline" description="Start, failed checks (up to 100), alerts sent, the acknowledgement and the recovery.">
            <Timeline
              items={tl.map((t, n) => ({
                id: String(n),
                title: t.title,
                time: new Date(t.time).toLocaleString(),
                description: t.message && <span className="whitespace-pre-line">{t.message}</span>,
                tone: TONE[t.status] ?? "neutral",
              }))}
            />
          </Panel>
          <CommentsPanel
            path={`${u.apiBase}/incidents/${i.id}/comments`}
            canWrite={u.canIn(i.project, "uptime.incidents.manage")}
            canModerate={u.canIn(i.project, "uptime.settings.manage")}
          />
        </>
      )}
    </div>
  );
}

// Shared with the monitor page; kept here so this page never pulls in the monitor page (and Recharts).
export const incidentColumns: Column<Incident>[] = [
  {
    id: "kind",
    header: "Incident",
    sortValue: (i) => i.kind,
    hideable: true, // first column on the monitor page, second on the Incidents page
    cell: (i) => (
      <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
        <span className="truncate">{i.kind === "down" ? "Down" : "Degraded"}</span>
        <span className="truncate text-sm font-normal text-ink-2" title={`${i.shortId} · ${i.cause}`}>
          <span className="font-mono">{i.shortId}</span> · {i.cause}
        </span>
      </span>
    ),
  },
  { id: "status", header: "Status", cell: (i) => <StatusBadge status={i.resolvedAt ? "up" : i.kind} />, sortValue: (i) => (i.resolvedAt ? "resolved" : i.kind), hideable: true },
  { id: "started", header: "Started", cell: (i) => <RelativeTime date={i.startedAt} />, sortValue: (i) => i.startedAt, firstSort: "desc", hideable: true },
  { id: "duration", header: "Duration", numeric: true, cell: (i) => `${fmtDuration(i.durationSeconds)}${i.resolvedAt ? "" : " so far"}`, sortValue: (i) => i.durationSeconds, firstSort: "desc", hideable: true },
  { id: "assignee", header: "Assignee", cell: (i) => personName(i.assignee), sortValue: (i) => (i.assignee ? personName(i.assignee) : ""), hideable: true },
  {
    id: "acknowledged",
    header: "Acknowledged",
    cell: (i) =>
      i.acknowledgedAt ? (
        <Badge tone="info" title={i.acknowledgedBy ? `By ${personName(i.acknowledgedBy)}` : undefined}>
          Acknowledged
        </Badge>
      ) : null,
    sortValue: (i) => i.acknowledgedAt ?? "",
    firstSort: "desc",
    hideable: true,
  },
];
