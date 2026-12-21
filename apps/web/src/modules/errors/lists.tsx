// SPDX-License-Identifier: AGPL-3.0-only

import { Link, useNavigate } from "react-router";
import { FilterChips } from "@a31labs/rax/chip-group";
import { clip } from "@/kernel/format";
import { List, Tag } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { ProjectCell } from "@/kernel/project-column";
import { crashFree, eventsMarkdown, releasesMarkdown } from "./ai";
import { fmt, IpLink, isIp, LevelBadge, LEVELS, LoadMore, ReleaseLink, searchTerm, shortId, textLink, useApi, useCursorList, useErrors, useParam, UserLink, useUrlSearch } from "./lib";
import type { ProjectEvent, Release } from "./types";

/** Columns of event lists (the Events page, entity pages): release and user link to their pages. */
export function eventColumns(e: ReturnType<typeof useErrors>): Column<ProjectEvent>[] {
  return [
    {
      id: "event",
      header: "Event",
      sortValue: (ev) => ev.message || ev.issueTitle,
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
    { id: "level", header: "Level", cell: (ev) => <LevelBadge level={ev.level} />, sortValue: (ev) => LEVELS.length - LEVELS.indexOf(ev.level), firstSort: "desc", hideable: true },
    { id: "environment", hideBelow: "md", header: "Environment", cell: (ev) => ev.environment ? <Link to={e.href("/issues", { status: "all", env: ev.environment })} className={textLink} title="Issues in this environment">{ev.environment}</Link> : null, sortValue: (ev) => ev.environment || null, hideable: true },
    { id: "release", hideBelow: "md", header: "Release", sortValue: (ev) => ev.release || null, hideable: true, cell: (ev) => (ev.release ? <ReleaseLink e={e} version={ev.release} project={ev.project} /> : null) },
    // The user label falls back to the IP when the SDK sent no id, email or username.
    { id: "user", hideBelow: "sm", header: "User", sortValue: (ev) => ev.user || null, hideable: true, cell: (ev) => ev.user && (isIp(ev.user) ? <IpLink org={e.org.slug} ip={ev.user} /> : <UserLink org={e.org.slug} user={ev.user} className="max-w-48" />) },
    { id: "time", header: "Time", cell: (ev) => <RelativeTime date={ev.timestamp} />, sortValue: (ev) => ev.timestamp, firstSort: "desc", hideable: true },
  ];
}

/** Recent events of the projects in view, newest first. Rows open the event inside its issue. */
export function EventsPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [query, setQuery, q] = useUrlSearch();
  // Exact filters from links elsewhere (client fields, releases); shown as chips that remove them.
  const { params, set } = useParam();
  const filters = (["issue", "tag", "ip", "release", "user"] as const).flatMap((k) => (params.get(k) ? [{ key: k, value: params.get(k)! }] : []));
  const list = useCursorList<ProjectEvent>(e.api("/events", { q, ...Object.fromEntries(filters.map((f) => [f.key, f.value])) }), "events");

  const columns = eventColumns(e);

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<List />}
        title="Events"
        actions={
          <>
            <AiActions org={e.org.slug} prompt="analyze" />
            <CopyForAI getText={() => eventsMarkdown(e.scopeName, [q && `search "${q}"`, ...filters.map((f) => `${f.key} ${f.value}`), e.environment ? `environment ${e.environment}` : "all environments"].filter(Boolean).join(", "), list.rows)} />
          </>
        }
      />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="Search events">
        <FilterChips
          items={filters.map((f) => ({ value: f.key, label: clip(f.key === "tag" ? f.value.replace(":", ": ") : `${f.key}: ${f.value}`) }))}
          onRemove={(key) => set({ [key]: null })}
        />
      </FilterBar>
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
      cell: (r) => <ReleaseLink e={e} version={r.version} project={r.project} />,
      sortValue: (r) => r.version,
    },
    // Unfiltered, releases of several projects share the list.
    ...(e.project ? [] : [{ id: "project", header: "Project", cell: (r: Release) => <ProjectCell slug={r.project} />, sortValue: (r: Release) => r.project, hideable: true }]),
    {
      id: "events",
      header: "Events",
      numeric: true,
      cell: (r) => <Link to={e.href("/events", { release: r.version, project: r.project })} className={textLink} title="Events of this release">{fmt(r.eventCount)}</Link>,
      sortValue: (r) => r.eventCount,
      firstSort: "desc",
      hideable: true,
    },
    {
      id: "newIssues",
      header: "New issues",
      numeric: true,
      cell: (r) => <Link to={e.href("/issues", { status: "all", q: searchTerm("firstRelease", r.version), project: r.project })} className={textLink} title="Issues first seen in this release">{fmt(r.newIssues)}</Link>,
      sortValue: (r) => r.newIssues,
      firstSort: "desc",
      hideable: true,
    },
    {
      id: "crashFree",
      header: "Crash-free",
      numeric: true,
      cell: (r) => (r.sessions ? <span title={`${fmt(r.crashedSessions)} of ${fmt(r.sessions)} sessions ended in a crash or unhandled error`}>{crashFree(r)}</span> : <span title="The SDK reported no sessions">-</span>),
      sortValue: (r) => (r.sessions ? 1 - r.crashedSessions / r.sessions : 2),
      hideable: true,
    },
    { id: "firstSeen", hideBelow: "md", header: "First seen", cell: (r) => <RelativeTime date={r.firstSeen} />, sortValue: (r) => r.firstSeen, firstSort: "desc", hideable: true },
    { id: "lastSeen", header: "Last seen", cell: (r) => <RelativeTime date={r.lastSeen} />, sortValue: (r) => r.lastSeen, firstSort: "desc", hideable: true },
  ];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Tag />}
        title="Releases"
        actions={
          <>
            <AiActions org={e.org.slug} prompt="analyze" />
            {res.data && <CopyForAI getText={() => releasesMarkdown(e.scopeName, e.environment, res.data!.releases)} />}
          </>
        }
      />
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
