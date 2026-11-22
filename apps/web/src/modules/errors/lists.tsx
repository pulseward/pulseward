import { Link, useNavigate, useSearchParams } from "react-router";
import { ChipGroup } from "@a31labs/rax/chip-group";
import { List, Tag } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { fmt, LevelBadge, LoadMore, shortId, textLink, useApi, useCursorList, useErrors, useUrlSearch } from "./lib";
import type { ProjectEvent, Release } from "./types";

/** Recent events of the projects in view, newest first. Rows open the event inside its issue. */
export function EventsPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [query, setQuery, q] = useUrlSearch();
  // Exact filters from links elsewhere (client fields, releases); shown as chips that remove them.
  const [params, setParams] = useSearchParams();
  const filters = (["tag", "ip", "release"] as const).flatMap((k) => (params.get(k) ? [{ key: k, value: params.get(k)! }] : []));
  const list = useCursorList<ProjectEvent>(e.api("/events", { q, ...Object.fromEntries(filters.map((f) => [f.key, f.value])) }), "events");

  const columns: Column<ProjectEvent>[] = [
    {
      id: "event",
      header: "Event",
      cell: (ev) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-sm 2xl:max-w-xl">
          <span className="truncate" title={ev.message || ev.issueTitle}>
            {ev.message || ev.issueTitle}
          </span>
          <span className="truncate text-sm font-normal text-ink-2">
            <span className="font-mono">{shortId(ev.project, ev.issueNumber)}</span>
            {ev.message && ev.message !== ev.issueTitle && ` · ${ev.issueTitle}`}
          </span>
        </span>
      ),
    },
    { id: "level", header: "Level", cell: (ev) => <LevelBadge level={ev.level} /> },
    { id: "environment", header: "Environment", cell: (ev) => ev.environment || null },
    { id: "release", header: "Release", cell: (ev) => (ev.release ? <span className="font-mono">{ev.release}</span> : null) },
    { id: "user", header: "User", cell: (ev) => ev.user && <span className="block max-w-48 truncate" title={ev.user}>{ev.user}</span> },
    { id: "time", header: "Time", cell: (ev) => <RelativeTime date={ev.timestamp} /> },
  ];

  return (
    <div className="flex flex-col gap-4">
      <PageHeader icon={<List />} title="Events" />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="Search events" />
      {filters.length > 0 && (
        <ChipGroup
          label="Active filters, press to remove"
          items={filters.map((f) => ({ value: f.key, label: `${f.key === "tag" ? "" : `${f.key}: `}${f.key === "tag" ? f.value.replace(":", ": ") : f.value}` }))}
          value={filters.map((f) => f.key)}
          onValueChange={(keep) =>
            setParams((p) => {
              for (const f of filters) if (!keep.includes(f.key)) p.delete(f.key);
              return p;
            })
          }
        />
      )}
      <DataTable
        label="Events"
        rows={list.rows}
        columns={columns}
        getRowId={(ev) => ev.eventId}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(ev) => e.href(`/issues/${shortId(ev.project, ev.issueNumber)}`, { event: ev.eventId })}
        onRowNavigate={(h) => navigate(h)}
        empty={q || filters.length ? { title: "No matching events", description: "Try a different search." } : { title: "No events yet", description: "Errors your app sends show up here." }}
      />
      <LoadMore list={list} />
    </div>
  );
}

export function ReleasesPage() {
  const e = useErrors();
  const res = useApi<{ releases: Release[] }>(e.api("/releases"));
  const columns: Column<Release>[] = [
    {
      id: "version",
      header: "Version",
      cell: (r) => (
        <Link to={e.href("/events", { release: r.version, project: r.project })} className={`font-mono break-all ${textLink}`} title="Events of this release">
          {r.version}
        </Link>
      ),
      sortValue: (r) => r.version,
    },
    // Unfiltered, releases of several projects share the list.
    ...(e.project ? [] : [{ id: "project", header: "Project", cell: (r: Release) => r.project, sortValue: (r: Release) => r.project }]),
    { id: "events", header: "Events", numeric: true, cell: (r) => fmt(r.eventCount), sortValue: (r) => r.eventCount, firstSort: "desc" },
    { id: "newIssues", header: "New issues", numeric: true, cell: (r) => fmt(r.newIssues), sortValue: (r) => r.newIssues, firstSort: "desc" },
    { id: "firstSeen", header: "First seen", cell: (r) => <RelativeTime date={r.firstSeen} />, sortValue: (r) => r.firstSeen, firstSort: "desc" },
    { id: "lastSeen", header: "Last seen", cell: (r) => <RelativeTime date={r.lastSeen} />, sortValue: (r) => r.lastSeen, firstSort: "desc" },
  ];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader icon={<Tag />} title="Releases" />
      <DataTable
        label="Releases"
        rows={res.data?.releases ?? []}
        columns={columns}
        getRowId={(r) => `${r.project}/${r.version}`}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        empty={{ title: "No releases yet", description: "Set the release option in your Sentry SDK to see releases here." }}
      />
    </div>
  );
}
