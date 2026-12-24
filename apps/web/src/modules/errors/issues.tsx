// SPDX-License-Identifier: AGPL-3.0-only

import { useMemo, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { CircleAlert, Link2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { Sparkline } from "@a31labs/rax/sparkline";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { issuesMarkdown } from "./ai";
import { capitalize, errorText, fmt, LevelBadge, LEVELS, personName, shortId, StatusBadge, useCursorList, useErrors, useUrlSearch } from "./lib";
import { SearchHelp } from "./search-help";
import { SavedSearches } from "./searches";
import { BulkActions, MAX_BULK } from "./triage";
import type { Issue } from "./types";

/** Title with short ID (it names the project) and culprit below; both truncate. */
export function IssueTitle({ issue }: { issue: Issue }) {
  return (
    <span className="flex max-w-[55vw] min-w-0 flex-col sm:max-w-sm lg:max-w-md xl:max-w-xl 2xl:max-w-2xl">
      <span className="truncate" title={issue.title}>
        {issue.title}
      </span>
      <span className="flex min-w-0 items-center gap-1 text-sm font-normal text-ink-2">
        <span className="shrink-0 font-mono">{shortId(issue.project, issue.number)}</span>
        {!!issue.links?.length && (
          <span className="inline-flex shrink-0 items-center" title={issue.links.map((l) => l.title || l.url).join(", ")}>
            <Link2 aria-hidden className="size-3.5" />
            <span className="sr-only">{issue.links.length === 1 ? "1 external link" : `${issue.links.length} external links`}</span>
          </span>
        )}
        {issue.culprit && <span className="truncate">· {issue.culprit}</span>}
      </span>
    </span>
  );
}

export const issueColumns: Column<Issue>[] = [
  { id: "issue", header: "Issue", cell: (i) => <IssueTitle issue={i} />, sortValue: (i) => i.title },
  // fatal first when sorted descending
  { id: "level", header: "Level", cell: (i) => <LevelBadge level={i.level} />, sortValue: (i) => LEVELS.length - LEVELS.indexOf(i.level), firstSort: "desc", hideable: true },
  { id: "events", header: "Events", numeric: true, cell: (i) => fmt(i.eventCount), sortValue: (i) => i.eventCount, firstSort: "desc", hideable: true },
  { id: "users", hideBelow: "md", header: "Users", numeric: true, cell: (i) => fmt(i.userCount), sortValue: (i) => i.userCount, firstSort: "desc", hideable: true },
  { id: "assignee", hideBelow: "lg", header: "Assignee", cell: (i) => i.assignee && <span className="block max-w-40 truncate" title={personName(i.assignee)}>{personName(i.assignee)}</span>, sortValue: (i) => (i.assignee ? personName(i.assignee) : null), hideable: true },
  { id: "lastSeen", hideBelow: "sm", header: "Last seen", cell: (i) => <RelativeTime date={i.lastSeen} />, sortValue: (i) => i.lastSeen, firstSort: "desc", hideable: true },
  { id: "firstSeen", hideBelow: "md", header: "First seen", cell: (i) => <RelativeTime date={i.firstSeen} />, sortValue: (i) => i.firstSeen, firstSort: "desc", hideable: true },
];

/** The list's Trend column (`?trend=24h|14d`): events per hour or day, from the issues API. */
const trendColumn = (trend: string): Column<Issue> => ({
  id: "trend",
  hideBelow: "md",
  header: "Trend",
  hideable: true,
  cell: (i) =>
    i.trend && (
      <Sparkline
        data={i.trend}
        area
        label={`Events per ${trend === "14d" ? "day, last 14 days" : "hour, last 24 hours"}: ${fmt(i.trend.reduce((a, b) => a + b, 0))} in total, at most ${fmt(Math.max(...i.trend))}`}
      />
    ),
});

/** The Status column, only when the list mixes statuses (status=all). */
const statusColumn: Column<Issue> = {
  id: "status",
  hideBelow: "sm",
  header: "Status",
  hideable: true,
  cell: (i) => <StatusBadge status={i.status} />,
};

/** Sort keys of the issues API (`sort`, with `order`); the issue list sorts by these columns on the server. */
const SORTS: Record<string, string> = { lastSeen: "last seen", firstSeen: "first seen", events: "events", users: "users" };
/** The issue list pages by cursor, so only the server's sort keys are sortable there. */
const serverColumns = issueColumns.map((c) => (c.id in SORTS ? c : { ...c, sortValue: undefined }));

const STATUSES = ["unresolved", "resolved", "ignored", "all"] as const;

/** Issue list. Filters live in the URL next to `env`, so a filtered list survives reload and can be shared. */
export function IssuesPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  // A trace: search (the Observe trace page links here) shows every status unless one is picked.
  const defaultStatus = /(^|\s)trace:/i.test(params.get("q") ?? "") ? "all" : "unresolved";
  const status = params.get("status") ?? defaultStatus;
  const level = params.get("level") ?? "";
  const sort = params.get("sort") ?? "lastSeen";
  const order = params.get("order") === "asc" ? "asc" : "desc";
  const trend = params.get("trend") === "14d" ? "14d" : "24h";

  const set = (key: string, value: string, fallback: string) =>
    setParams((p) => {
      if (value === fallback) p.delete(key);
      else p.set(key, value);
      return p;
    });

  const [query, setQuery, q] = useUrlSearch();

  const filter = { status, level, q };
  const listPath = e.api("/issues", { ...filter, sort, order: order === "asc" ? order : "", trend });
  const list = useCursorList<Issue>(listPath, "issues");
  const total = list.data?.total as number | undefined; // first page: matches up to MAX_BULK + 1
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [allMatching, setAllMatching] = useState(false);
  // A new filter, search, sorting or scope clears the selection, so bulk actions never hit hidden issues.
  const selectKey = e.api("/issues", { ...filter, sort, order });
  const [selectedFor, setSelectedFor] = useState(selectKey);
  if (selectedFor !== selectKey) {
    setSelectedFor(selectKey);
    setSelected(new Set());
    setAllMatching(false);
  }
  const select = (s: Set<string>) => {
    setSelected(s);
    setAllMatching(false);
  };
  const inputRef = useRef<HTMLInputElement>(null);
  const mixed = status === "all";
  const columns = useMemo(() => [...serverColumns.slice(0, 1), trendColumn(trend), ...(mixed ? [statusColumn] : []), ...serverColumns.slice(1)], [trend, mixed]);
  const canTriage = e.can("errors.issues.manage");

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<CircleAlert />}
        title="Issues"
        description={total !== undefined ? `${total > MAX_BULK ? `More than ${fmt(MAX_BULK)}` : fmt(total)} ${total === 1 ? "issue matches" : "issues match"}` : undefined}
        actions={
          <>
            <AiActions org={e.org.slug} prompt="analyze" />
            <CopyForAI
              getText={() =>
                issuesMarkdown(
                  e.scopeName,
                  [`status ${status}`, level && `level ${level}`, q && `search "${q}"`, `sorted by ${SORTS[sort] ?? sort}${order === "asc" ? " (ascending)" : ""}`, e.environment ? `environment ${e.environment}` : "all environments", `${list.rows.length} shown`]
                    .filter(Boolean)
                    .join(", "),
                  list.rows,
                )
              }
            />
          </>
        }
      />
      <FilterBar query={query} onQueryChange={setQuery} inputRef={inputRef} placeholder="Search text, is:resolved, release:1.2, browser.name:Chrome" active={[status !== defaultStatus, level].filter(Boolean).length}>
        <SearchHelp query={query} onQueryChange={setQuery} inputRef={inputRef} />
        <SavedSearches />
        <SegmentedControl
          label="Status"
          value={status}
          onValueChange={(v) => set("status", v, defaultStatus)}
          items={STATUSES.map((s) => ({ value: s, label: capitalize(s) }))}
        />
        <Select
          aria-label="Level"
          className="w-full sm:w-40"
          value={level}
          onValueChange={(v) => set("level", v, "")}
          items={[{ value: "", label: "All levels" }, ...LEVELS.map((l) => ({ value: l, label: capitalize(l) }))]}
        />
        <SegmentedControl
          label="Trend"
          value={trend}
          onValueChange={(v) => set("trend", v, "24h")}
          items={[
            { value: "24h", label: "24h", title: "Trend over the last 24 hours" },
            { value: "14d", label: "14d", title: "Trend over the last 14 days" },
          ]}
        />
      </FilterBar>
      <DataTable
        label="Issues"
        rows={list.rows}
        columns={columns}
        getRowId={(i) => shortId(i.project, i.number)}
        manual={{
          sort: { id: sort, desc: order === "desc" },
          onSortChange: (s) =>
            setParams((p) => {
              if (!s || s.id === "lastSeen") p.delete("sort");
              else p.set("sort", s.id);
              if (s && !s.desc) p.set("order", "asc");
              else p.delete("order");
              return p;
            }),
          onLoadMore: () => void list.loadMore(),
          hasMore: !!list.next,
          loadingMore: list.loadingMore,
          total: list.rows.length,
        }}
        selectable={canTriage}
        selected={selected}
        onSelectedChange={select}
        state={list.state}
        error={errorText(list.error, "q")}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(i) => e.href(`/issues/${shortId(i.project, i.number)}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={
          status === "unresolved" && !level && !q
            ? { title: "No unresolved issues", description: "New errors from your app show up here." }
            : { title: "No matching issues", description: "Try a different filter." }
        }
      />
      {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
      <BulkActions
        selected={selected}
        onClear={() => select(new Set())}
        onDone={list.reload}
        matching={
          total !== undefined && list.rows.length > 0 && selected.size === list.rows.length && total > list.rows.length
            ? { total, all: allMatching, onAllChange: setAllMatching, filter }
            : undefined
        }
      />
    </div>
  );
}
