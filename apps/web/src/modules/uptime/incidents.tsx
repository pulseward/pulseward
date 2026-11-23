import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Siren } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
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
import { CopyForAI } from "@/kernel/copy-for-ai";
import { incidentMarkdown } from "./ai";
import { incidentColumns } from "./monitor";
import { fmtDuration, StatusBadge, textLink, useApi, usePoll, useUptime, validId } from "./lib";
import { ApiError } from "@/kernel/api";
import type { Incident, TimelineEntry } from "./types";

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
  const [query, setQuery, applied] = useDebouncedParam("q");
  const res = useApi<{ incidents: Incident[]; open: number }>(u.api("/incidents", { status: status === "all" ? null : status }));
  usePoll(res.reload);
  const columns: Column<Incident>[] = withProjectColumn(!u.project, [
    {
      id: "monitor",
      header: "Monitor",
      sortValue: (i) => i.monitorName,
      cell: (i) => (
        <span className="flex max-w-56 min-w-0 flex-col">
          <span className="truncate">{i.monitorName}</span>
        </span>
      ),
    },
    ...incidentColumns,
  ]);
  return (
    <div className="flex flex-col gap-4">
      <PageHeader icon={<Siren />} title="Incidents" />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="Search monitors">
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
        {res.data && res.data.open > 0 && status !== "open" && (
          <Link to={u.href("/incidents", { status: "open" })} className={textLink}>
            {res.data.open} open
          </Link>
        )}
      </FilterBar>
      <DataTable
        label="Incidents"
        rows={res.data?.incidents ?? []}
        columns={columns}
        getRowId={(i) => i.id}
        globalFilter={applied}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={50}
        rowHref={(i) => u.href(`/incidents/${i.id}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{
          title: status === "open" ? "No open incidents" : "No incidents",
          description: "An incident opens when a monitor goes down or degraded and closes when it recovers.",
        }}
      />
    </div>
  );
}

const TONE: Record<string, "danger" | "warn" | "ok" | "info" | "neutral"> = { down: "danger", degraded: "warn", up: "ok", sent: "info", failed: "danger", pending: "neutral" };

export function IncidentPage() {
  const u = useUptime();
  const id = validId(useParams().id);
  const res = useApi<{ incident: Incident; timeline: TimelineEntry[] }>(id && u.api(`/incidents/${id}`));
  if (!id || (res.error instanceof ApiError && res.error.status === 404))
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Siren />} title="Incident" />
        <Panel>
          <EmptyState
            title="Incident not found"
            description="It may belong to a deleted monitor or a project you cannot see."
            action={
              <ButtonLink href={u.href("/incidents")} variant="primary">
                Back to incidents
              </ButtonLink>
            }
          />
        </Panel>
      </div>
    );
  if (res.error)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Siren />} title="Incident" />
        <Alert tone="danger" title="Could not load the incident">
          {res.error.message}{" "}
          <Button size="sm" onClick={res.reload}>
            Retry
          </Button>
        </Alert>
      </div>
    );
  const i = res.data?.incident;
  const tl = res.data?.timeline ?? [];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Siren />}
        title={i ? `${i.monitorName} ${i.kind}` : "Incident"}
        breadcrumbs={[{ label: "Incidents", href: u.href("/incidents") }, { label: i?.monitorName ?? "…" }]}
        actions={i && <CopyForAI getText={() => incidentMarkdown(i, tl)} />}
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
                { key: "Cause", value: i.cause },
                { key: "Started", value: <RelativeTime date={i.startedAt} /> },
                { key: "Resolved", value: i.resolvedAt ? <RelativeTime date={i.resolvedAt} /> : "Ongoing" },
                { key: "Duration", value: fmtDuration(i.durationSeconds) },
                { key: "Incident ID", value: <Copyable value={i.id} what="incident ID" mono /> },
              ]}
            />
          </Panel>
          <Panel title="Timeline" description="Start, failed checks (up to 100), alerts sent and the recovery.">
            <Timeline
              items={tl.map((t, n) => ({
                id: String(n),
                title: t.title,
                time: new Date(t.time).toLocaleString(),
                description: t.message,
                tone: TONE[t.status] ?? "neutral",
              }))}
            />
          </Panel>
        </>
      )}
    </div>
  );
}
