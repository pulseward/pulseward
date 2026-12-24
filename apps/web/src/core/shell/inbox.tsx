// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { Inbox } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { AiActions } from "@/kernel/ai-actions";
import { ApiError } from "@/kernel/api";
import { CopyForAI, md } from "@/kernel/copy-for-ai";
import { useTenant } from "@/kernel/context";
import { textLink } from "@/kernel/entity-link";
import { personName } from "@/kernel/format";
import type { InboxItem, InboxSection, ModuleDef } from "@/kernel/module";
import { withProjectColumn } from "@/kernel/project-column";
import { useDebouncedParam } from "@/kernel/url-state";
import { modules } from "@/modules";
import { summaryHref, visibleModules } from "./routing";

type Row = InboxItem & { key: string; module: ModuleDef };
type Loaded = { module: ModuleDef; section: InboxSection | null; error?: string };

/** Loads every visible product's part of the Inbox at once; a product the user cannot list (404) is left out. */
function useInbox(mine: boolean) {
  const { org, project, can, moduleEnabled } = useTenant();
  const products = visibleModules(modules, can, moduleEnabled).filter((m) => m.inbox);
  const ids = products.map((m) => m.id).join(",");
  const [state, setState] = useState<{ key: string; loaded: Loaded[] } | null>(null);
  const [tick, setTick] = useState(0);
  const key = `${org.slug}/${project?.slug ?? ""}/${mine}/${ids}/${tick}`;
  useEffect(() => {
    const ac = new AbortController();
    void Promise.all(
      products.map((m) =>
        m.inbox!(org.slug, ac.signal, { mine, project: project?.slug }).then(
          (section): Loaded => ({ module: m, section }),
          (e: Error): Loaded => ({ module: m, section: null, error: e instanceof ApiError && e.status === 404 ? undefined : e.message }),
        ),
      ),
    ).then((loaded) => {
      if (!ac.signal.aborted) setState({ key, loaded });
    });
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps -- key covers org, project, mine, the products and the reload tick
  }, [key]);
  return { loaded: state?.key === key ? state.loaded : null, reload: () => setTick((n) => n + 1) };
}

/** /:org/inbox: what needs attention in every product, or what is assigned to me, newest first. */
export function InboxPage() {
  const { org, project } = useTenant();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const mine = params.get("view") === "mine";
  const [query, setQuery, applied] = useDebouncedParam("q");
  const { loaded, reload } = useInbox(mine);
  const href = (m: ModuleDef, path: string) => summaryHref(org.slug, m.id, path, project?.slug ?? null);

  const rows: Row[] = (loaded ?? [])
    .flatMap((l) => (l.section?.items ?? []).map((i) => ({ ...i, key: `${l.module.id}:${i.id}`, module: l.module })))
    .sort((a, b) => b.since.localeCompare(a.since));
  const links = (loaded ?? []).flatMap((l) => (l.section?.items.length ? l.section.links.map((x) => ({ ...x, module: l.module })) : []));
  const failed = (loaded ?? []).filter((l) => l.error);
  // Products whose section is capped: say so instead of hiding the rest.
  const capped = (loaded ?? []).flatMap((l) => {
    const s = l.section;
    if (!s?.items.length) return [];
    if (s.total !== undefined && s.total > s.items.length) return [{ module: l.module, text: `showing ${s.items.length} of ${s.total.toLocaleString()}` }];
    return s.more ? [{ module: l.module, text: `showing the first ${s.items.length}` }] : [];
  });

  const columns: Column<Row>[] = withProjectColumn(!project, [
    {
      id: "title",
      header: "Item",
      sortValue: (r) => r.title,
      cell: (r) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-xl">
          <span className="truncate" title={r.title}>{r.title}</span>
          {r.detail && <span className="truncate text-sm font-normal text-ink-2" title={r.detail}>{r.detail}</span>}
        </span>
      ),
    },
    {
      id: "product",
      header: "Product",
      hideable: true,
      hideBelow: "md",
      sortValue: (r) => r.module.label,
      cell: (r) => (
        <span className="flex items-center gap-2">
          <r.module.icon aria-hidden className="size-4" />
          {r.module.label}
        </span>
      ),
    },
    { id: "state", header: "State", hideable: true, sortValue: (r) => ({ danger: 0, warn: 1, info: 2 })[r.tone], cell: (r) => <Badge tone={r.tone}>{r.label}</Badge> },
    { id: "since", header: "Since", hideable: true, sortValue: (r) => r.since, firstSort: "desc", cell: (r) => <RelativeTime date={r.since} /> },
    { id: "assignee", header: "Assignee", hideable: true, hideBelow: "md", sortValue: (r) => (r.assignee ? personName(r.assignee) : ""), cell: (r) => (r.assignee === undefined ? "" : personName(r.assignee)) },
  ]);

  // The rows the search shows (DataTable's default globalFilter: any column's sortValue contains it), for Copy for AI.
  const shown = (list: Row[]) => (applied ? list.filter((r) => columns.some((c) => String(c.sortValue?.(r) ?? "").toLowerCase().includes(applied.toLowerCase()))) : list);

  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Inbox />}
        title="Inbox"
        description="Open work from every product: regressed and new issues, high and critical findings, unacknowledged open incidents and firing alerts."
        actions={
          <>
            {loaded && rows.length > 0 && <CopyForAI getText={() => inboxMarkdown(shown(rows), { org: org.name, project: project?.name, mine, search: applied, origin: window.location.origin, href })} />}
            <AiActions org={org.slug} prompt="check" project={project?.slug} />
          </>
        }
      />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="Search" active={mine ? 1 : 0}>
        <SegmentedControl
          label="View"
          value={mine ? "mine" : "open"}
          onValueChange={(v) =>
            setParams((p) => {
              if (v === "mine") p.set("view", "mine");
              else p.delete("view");
              return p;
            })
          }
          items={[
            { value: "open", label: "Needs attention" },
            { value: "mine", label: "Assigned to me" },
          ]}
        />
      </FilterBar>
      {failed.map((l) => (
        <Alert key={l.module.id} tone="danger" title={`Could not load ${l.module.label}`}>
          {l.error}
        </Alert>
      ))}
      {failed.length > 0 && (
        <Button className="self-start" onClick={reload}>
          Retry
        </Button>
      )}
      <DataTable
        label="Inbox"
        rows={rows}
        columns={columns}
        getRowId={(r) => r.key}
        globalFilter={applied}
        state={loaded ? "ready" : "loading"}
        pageSize={50}
        rowHref={(r) => href(r.module, r.path)}
        onRowNavigate={(h) => navigate(h)}
        empty={failed.length > 0 ? { title: "Not everything could be loaded", description: "There may be open work in the products named above." } : {
          title: mine ? "Nothing assigned to you" : "Nothing needs attention",
          description: mine ? "Issues, findings and incidents assigned to you show up here while they are open." : "Regressed and new issues, high and critical findings, unacknowledged open incidents and firing alerts show up here.",
        }}
      />
      {capped.length > 0 && (
        <p className="m-0 text-sm text-ink-2">
          {capped.map((c) => `${c.module.label}: ${c.text}`).join(" · ")}. The links below open the full lists.
        </p>
      )}
      {links.length > 0 && (
        <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          {links.map((l) => (
            <Link key={`${l.module.id}:${l.path}`} to={href(l.module, l.path)} className={textLink}>
              {l.module.label}: {l.label}
            </Link>
          ))}
        </div>
      )}
    </div>
  );
}

/** Copy for AI of the Inbox: the open items as a table, each with its dashboard link. */
function inboxMarkdown(rows: Row[], c: { org: string; project?: string; mine: boolean; search: string; origin: string; href: (m: ModuleDef, path: string) => string }) {
  const scope = `the organization "${c.org}"${c.project ? `, project "${c.project}"` : ""}${c.search ? `, matching "${c.search}"` : ""}`;
  return [
    md.heading(1, `Pulseward Inbox: ${c.mine ? "assigned to me" : "needs attention"}`),
    `Open work across products in ${scope}, newest first.`,
    md.table(
      ["Item", "Detail", "Product", "Project", "State", "Since", "Assignee", "Link"],
      rows.map((r) => [r.title, r.detail, r.module.label, r.project, r.label, r.since, r.assignee === undefined ? "" : personName(r.assignee), c.origin + c.href(r.module, r.path)]),
    ),
    "Which of these matter most, what do they have in common, and what should I do first?",
  ].join("\n\n");
}
