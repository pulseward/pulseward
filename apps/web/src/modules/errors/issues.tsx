import { useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { CircleAlert } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { issuesMarkdown } from "./ai";
import { capitalize, errorText, fmt, LevelBadge, LEVELS, LoadMore, useCursorList, useErrors, useUrlSearch } from "./lib";
import { BulkActions, personName } from "./triage";
import type { Issue } from "./types";

/** Title with short ID and culprit below; both truncate. */
export function IssueTitle({ issue, shortId }: { issue: Issue; shortId: string }) {
  return (
    <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md lg:max-w-xl">
      <span className="truncate" title={issue.title}>
        {issue.title}
      </span>
      <span className="truncate text-sm font-normal text-ink-2">
        <span className="font-mono">{shortId}</span>
        {issue.culprit && ` · ${issue.culprit}`}
      </span>
    </span>
  );
}

export const issueColumns = (shortId: (n: number) => string): Column<Issue>[] => [
  { id: "issue", header: "Issue", cell: (i) => <IssueTitle issue={i} shortId={shortId(i.number)} /> },
  { id: "level", header: "Level", cell: (i) => <LevelBadge level={i.level} /> },
  { id: "events", header: "Events", numeric: true, cell: (i) => fmt(i.eventCount) },
  { id: "users", header: "Users", numeric: true, cell: (i) => fmt(i.userCount) },
  { id: "assignee", header: "Assignee", cell: (i) => i.assignee && <span className="block max-w-40 truncate">{personName(i.assignee)}</span> },
  { id: "lastSeen", header: "Last seen", cell: (i) => <RelativeTime date={i.lastSeen} /> },
  { id: "firstSeen", header: "First seen", cell: (i) => <RelativeTime date={i.firstSeen} /> },
];

const STATUSES = ["unresolved", "resolved", "ignored", "all"] as const;
const ALL = "*";
const SORTS = [
  { value: "lastSeen", label: "Last seen" },
  { value: "firstSeen", label: "First seen" },
  { value: "events", label: "Most events" },
];

/** Issue list. Filters live in the URL next to `env`, so a filtered list survives reload and can be shared. */
export function IssuesPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const status = params.get("status") ?? "unresolved";
  const level = params.get("level") ?? "";
  const sort = params.get("sort") ?? "lastSeen";

  const set = (key: string, value: string, fallback: string) =>
    setParams((p) => {
      if (value === fallback) p.delete(key);
      else p.set(key, value);
      return p;
    });

  const [query, setQuery, q] = useUrlSearch();

  const list = useCursorList<Issue>(e.api("/issues", { status, level, q, sort }), "issues");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const canTriage = e.can("errors.issues.manage");

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<CircleAlert />}
        title="Issues"
        actions={
          <CopyForAI
            getText={() =>
              issuesMarkdown(
                e.project.name,
                [`status ${status}`, level && `level ${level}`, q && `search "${q}"`, `sorted by ${SORTS.find((s) => s.value === sort)?.label ?? sort}`, e.environment ? `environment ${e.environment}` : "all environments", `${list.rows.length} shown`]
                  .filter(Boolean)
                  .join(", "),
                list.rows,
                e.shortId,
              )
            }
          />
        }
      />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="Search text, is:resolved, release:1.2, browser:Chrome">
        <SegmentedControl
          label="Status"
          value={status}
          onValueChange={(v) => set("status", v, "unresolved")}
          items={STATUSES.map((s) => ({ value: s, label: capitalize(s) }))}
        />
        <Select
          aria-label="Level"
          className="w-full sm:w-40"
          value={level || ALL}
          onValueChange={(v) => set("level", v === ALL ? "" : v, "")}
          items={[{ value: ALL, label: "All levels" }, ...LEVELS.map((l) => ({ value: l, label: capitalize(l) }))]}
        />
        <Select aria-label="Sort" className="w-full sm:w-44" value={sort} onValueChange={(v) => set("sort", v, "lastSeen")} items={SORTS} />
      </FilterBar>
      <DataTable
        label="Issues"
        rows={list.rows}
        columns={issueColumns(e.shortId)}
        getRowId={(i) => String(i.number)}
        selectable={canTriage}
        selected={selected}
        onSelectedChange={setSelected}
        state={list.state}
        error={errorText(list.error, "q")}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(i) => e.href(`/issues/${i.number}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={
          status === "unresolved" && !level && !q
            ? { title: "No unresolved issues", description: "New errors from your app show up here." }
            : { title: "No matching issues", description: "Try a different filter." }
        }
      />
      <LoadMore list={list} />
      <BulkActions selected={selected} onClear={() => setSelected(new Set())} onDone={list.reload} />
    </div>
  );
}
