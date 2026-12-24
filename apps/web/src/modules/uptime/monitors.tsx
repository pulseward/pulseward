// SPDX-License-Identifier: AGPL-3.0-only

import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, Navigate, useNavigate, useSearchParams } from "react-router";
import { BellMinus, BellPlus, ChevronDown, ChevronRight, Download, Pause, Pencil, Play, Plus, Radio, RefreshCw, Trash2, Upload } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Combobox } from "@a31labs/rax/combobox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { EmptyState } from "@a31labs/rax/empty-state";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { MultiSelect, Select } from "@a31labs/rax/select";
import { SelectionBar } from "@a31labs/rax/selection-bar";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Sparkline } from "@a31labs/rax/sparkline";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { useAction } from "@/kernel/data";
import { SetupOverlay } from "@/kernel/setup-guide";
import { monitorsMarkdown } from "./ai";
import { BulkChannelsDialog, type ChannelAction } from "./bulk-channels";
import { BulkSettingsDialog } from "./bulk-settings";
import { ImportDialog } from "./import";
import { CertBadge, fmtMs, fmtPct, HeartbeatBar, LoadError, shownStatus, StatusBadge, TagPill, textLink, TYPE_LABEL, TYPES, useApi, usePoll, useUptime } from "./lib";
import type { Monitor } from "./types";

/** Status chips: what a person filters by (paused wins, maintenance is shown on its own). */
export const STATUS_CHIPS = ["down", "degraded", "up", "pending", "paused", "maintenance"] as const;
type Chip = (typeof STATUS_CHIPS)[number];
const CHIP_LABEL: Record<Chip, string> = { down: "Down", degraded: "Degraded", up: "Up", pending: "Pending", paused: "Paused", maintenance: "Maintenance" };
const ORDER = ["down", "degraded", "pending", "up", "paused"];

export const chipOf = (m: Monitor): Chip => (m.inMaintenance && !m.paused ? "maintenance" : (shownStatus(m) as Chip));
const splitList = (v: string | null) => (v ? v.split(",").filter(Boolean) : []);

/** tls: "" all, "problems" = a problem finding, "any" = any TLS finding (tlsfindings.go). */
export type ListFilters = { q: string; status: string[]; type: string; tags: string[]; group: string; sort: string; tls: string };

/** The filter state of the monitor list, kept in the URL (shareable, back button works). */
export function useListFilters() {
  const [params, setParams] = useSearchParams();
  // Same object while the URL stays: the list memoizes filtering and sections on it.
  const f = useMemo<ListFilters>(
    () => ({
      q: params.get("q") ?? "",
      status: splitList(params.get("status")),
      type: params.get("type") ?? "",
      tags: splitList(params.get("tag")),
      group: params.get("group") ?? "group",
      sort: params.get("sort") ?? "status",
      tls: params.get("tls") ?? "",
    }),
    [params],
  );
  const set = (key: string, value: string | string[]) =>
    setParams(
      (p) => {
        const v = Array.isArray(value) ? value.join(",") : value;
        const def = ({ group: "group", sort: "status" } as Record<string, string>)[key];
        if (v && v !== def) p.set(key, v);
        else p.delete(key);
        return p;
      },
      { replace: key === "q" },
    );
  return [f, set] as const;
}

/** Applies search, status, type and tag filters (search covers name, target, description and tags). */
export function filterMonitors(all: Monitor[], f: ListFilters) {
  const q = f.q.trim().toLowerCase();
  return all.filter(
    (m) =>
      (!q || [m.name, m.target, m.description, ...m.tags.map((t) => t.name)].some((s) => s.toLowerCase().includes(q))) &&
      (f.status.length === 0 || f.status.includes(chipOf(m)) || f.status.includes(shownStatus(m)) || (f.status.includes("maintenance") && m.inMaintenance)) &&
      (!f.type || m.type === f.type) &&
      f.tags.every((t) => m.tags.some((x) => x.name === t)) &&
      (!f.tls || !!m.tlsFindings?.some((x) => f.tls === "any" || x.level === "problem")),
  );
}

const sorters: Record<string, (a: Monitor, b: Monitor) => number> = {
  status: (a, b) => ORDER.indexOf(shownStatus(a)) - ORDER.indexOf(shownStatus(b)) || a.name.localeCompare(b.name),
  name: (a, b) => a.name.localeCompare(b.name),
  uptime: (a, b) => (a.uptime24h ?? 101) - (b.uptime24h ?? 101),
  response: (a, b) => (b.lastResponseMs ?? -1) - (a.lastResponseMs ?? -1),
  recent: (a, b) => b.statusSince.localeCompare(a.statusSince),
};

type Section = { key: string; title: string; group?: Monitor; rows: Monitor[] };

/**
 * Splits the filtered rows into sections for "group by". By group: "<project>" (not in a group), then
 * "<project> - <group>" per project; `projectName` null (a project filter) leaves the project out.
 */
export function sections(all: Monitor[], shown: Monitor[], f: ListFilters, projectName: ((slug: string) => string) | null = null): Section[] {
  const sorted = [...shown].sort(sorters[f.sort] ?? sorters.status);
  if (f.group === "project" || f.group === "tag") {
    const by = new Map<string, Monitor[]>();
    for (const m of sorted) {
      const keys = f.group === "project" ? [m.project] : m.tags.length ? m.tags.map((t) => t.name) : ["(no tag)"];
      for (const k of keys) {
        const rows = by.get(k);
        if (rows) rows.push(m);
        else by.set(k, [m]);
      }
    }
    return [...by.entries()].sort(([a], [b]) => a.localeCompare(b)).map(([k, rows]) => ({ key: k, title: k, rows }));
  }
  if (f.group === "group") {
    const name = projectName ?? ((slug: string) => slug);
    const out: (Section & { project: string; sub: string })[] = [];
    const inGroup = new Set<string>();
    for (const g of all.filter((m) => m.type === "group")) {
      const rows = sorted.filter((m) => m.parentId === g.id);
      rows.forEach((m) => inGroup.add(m.id));
      if (rows.length || shown.includes(g))
        out.push({ key: g.id, title: projectName ? `${projectName(g.project)} - ${g.name}` : g.name, group: g, rows, project: g.project, sub: g.name });
    }
    const hasGroups = out.length > 0;
    const rest = new Map<string, Monitor[]>();
    for (const m of sorted) if (m.type !== "group" && !inGroup.has(m.id)) rest.set(m.project, [...(rest.get(m.project) ?? []), m]);
    for (const [project, rows] of rest)
      out.push({ key: `project:${project}`, title: projectName ? projectName(project) : hasGroups ? "Not in a group" : "", rows, project, sub: "" });
    return out.sort((a, b) => name(a.project).localeCompare(name(b.project)) || a.sub.localeCompare(b.sub));
  }
  return [{ key: "", title: "", rows: sorted }];
}

/** The monitor list: Uptime Kuma's list with a filter bar, status chips, groups and bulk actions. */
export function MonitorsPage() {
  const u = useUptime();
  const navigate = useNavigate();
  const [f, set] = useListFilters();
  const res = useApi<{ monitors: Monitor[] }>(u.api("/monitors"));
  usePoll(res.reload);
  const all = useMemo(() => res.data?.monitors ?? [], [res.data]);
  const shown = useMemo(() => filterMonitors(all, f), [all, f]);
  const { projects } = useTenant();
  const projectName = useMemo(
    () => (u.project ? null : (slug: string) => projects.find((p) => p.slug === slug)?.name ?? slug),
    [u.project, projects],
  );
  const secs = useMemo(() => sections(all, shown, f, projectName), [all, shown, f, projectName]);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // Changing a filter or the scope clears the selection, so bulk actions never hit hidden monitors.
  const scope = [u.api("/monitors"), f.q, f.status, f.type, f.tags, f.tls].join("|");
  const [selectedFor, setSelectedFor] = useState(scope);
  if (selectedFor !== scope) {
    setSelectedFor(scope);
    setSelected(new Set());
  }
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const act = useAction();
  const toast = useToast();
  const [confirm, setConfirm] = useState(false);
  const [importing, setImporting] = useState(false);
  const [channelAction, setChannelAction] = useState<ChannelAction | null>(null);
  const [editing, setEditing] = useState(false);
  const listRef = useRef<HTMLDivElement>(null);
  const canManage = u.can("uptime.monitors.manage");
  const canSelect = (m: Monitor) => u.canIn(m.project, "uptime.monitors.manage");

  // One pass: the other filters applied, then counted per chip (maintenance = in a window, like the status filter).
  const statusCounts = useMemo(() => {
    const counts = Object.fromEntries(STATUS_CHIPS.map((c) => [c, 0])) as Record<Chip, number>;
    for (const m of filterMonitors(all, { ...f, status: [] })) {
      const c = chipOf(m);
      if (c !== "maintenance" && c in counts) counts[c]++;
      if (m.inMaintenance) counts.maintenance++;
    }
    return counts;
  }, [all, f]);
  const tlsCounts = useMemo(() => {
    const rest = filterMonitors(all, { ...f, tls: "" });
    return { problems: filterMonitors(rest, { ...f, tls: "problems" }).length, any: filterMonitors(rest, { ...f, tls: "any" }).length };
  }, [all, f]);
  const tagOptions = [...new Map(all.flatMap((m) => m.tags).map((t) => [t.name, t])).values()].sort((a, b) => a.name.localeCompare(b.name));
  const visibleIds = [...new Set(secs.flatMap((s) => (collapsed.has(s.key) ? [] : s.rows.filter(canSelect).map((m) => m.id))))];
  // Stable callbacks for the memoized rows.
  const toggle = useCallback(
    (id: string) =>
      setSelected((s) => {
        const n = new Set(s);
        if (n.has(id)) n.delete(id);
        else n.add(id);
        return n;
      }),
    [],
  );
  const [, setParams] = useSearchParams();
  const addTag = useCallback(
    (t: string) =>
      setParams((p) => {
        p.set("tag", [...new Set([...splitList(p.get("tag")), t])].join(","));
        return p;
      }),
    [setParams],
  );
  const open = useCallback((h: string) => void navigate(h), [navigate]);

  const bulk = (action: "pause" | "resume" | "check" | "delete") =>
    act.run(async () => {
      const r = await api<{ affected: number }>(`${u.apiBase}/monitors/bulk`, { method: "POST", body: { ids: [...selected], action } });
      if (action === "delete") setSelected(new Set());
      res.reload();
      const done = { pause: "paused", resume: "resumed", check: "queued for a check", delete: "deleted" }[action];
      toast.show({ title: `${r.affected} ${r.affected === 1 ? "monitor" : "monitors"} ${done}`, tone: "ok", duration: 4000 });
    }, action);

  const exportJson = () =>
    act.run(async () => {
      const data = await api<unknown>(u.api("/monitors/export"));
      const url = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], { type: "application/json" }));
      const a = Object.assign(document.createElement("a"), { href: url, download: `uptime-monitors-${new Date().toISOString().slice(0, 10)}.json` });
      a.click();
      URL.revokeObjectURL(url);
    }, "export");

  // Keyboard, anywhere on the page but in text fields and open dialogs or menus: arrow keys move
  // between rows (from outside the list to the first one), x toggles the focused row's selection.
  const onKey = (ev: KeyboardEvent) => {
    const t = ev.target as HTMLElement;
    if (ev.altKey || ev.ctrlKey || ev.metaKey || t.closest("input:not([type=checkbox]), textarea, select, [contenteditable=true], [role=dialog], [role=menu], [role=listbox]")) return;
    const rows = [...(listRef.current?.querySelectorAll<HTMLElement>("[data-row-link]") ?? [])];
    const i = rows.indexOf(document.activeElement as HTMLElement);
    if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
      ev.preventDefault();
      rows[Math.max(0, Math.min(rows.length - 1, i + (ev.key === "ArrowDown" ? 1 : -1)))]?.focus();
    } else if (ev.key === "x" && i >= 0 && all.some((m) => m.id === rows[i]!.dataset.rowLink && canSelect(m))) {
      ev.preventDefault();
      toggle(rows[i]!.dataset.rowLink!);
    }
  };

  useEffect(() => {
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }); // ponytail: re-subscribes each render so onKey sees the current rows and selection

  const filtered = !!(f.q || f.status.length || f.type || f.tags.length || f.tls);

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <PageHeader
        icon={<Radio />}
        title="Monitors"
        actions={
          <div className="flex flex-wrap gap-2">
            <AiActions org={u.org.slug} prompt="analyze" />
            <CopyForAI getText={() => monitorsMarkdown("Monitors", shown, { status: f.status.join(","), type: f.type, q: f.q, project: u.project?.slug })} />
            <Button onClick={() => void exportJson()}>
              <Download aria-hidden size={16} /> Export
            </Button>
            {canManage && (
              <Button onClick={() => setImporting(true)}>
                <Upload aria-hidden size={16} /> Import
              </Button>
            )}
            {canManage && (
              <ButtonLink href={u.href("/monitors/new")} variant="primary">
                <Plus aria-hidden size={16} /> New monitor
              </ButtonLink>
            )}
          </div>
        }
      />
      {/* On phones the filters pair up: half the row minus half of FilterBar's 12px gap. */}
      <FilterBar query={f.q} onQueryChange={(v) => set("q", v)} placeholder="Search monitors" active={[f.status.length, f.type, f.tls, f.tags.length].filter(Boolean).length}>
        <MultiSelect
          aria-label="Status"
          className="w-[calc(50%-6px)] sm:w-40"
          value={f.status as Chip[]}
          onValueChange={(v) => set("status", v)}
          placeholder="All statuses"
          items={STATUS_CHIPS.map((c) => ({ value: c, label: `${CHIP_LABEL[c]} (${statusCounts[c]})` }))}
        />
        <Select
          aria-label="Type"
          className="w-[calc(50%-6px)] sm:w-36"
          value={f.type}
          onValueChange={(v) => set("type", v)}
          items={[{ value: "", label: "All types" }, ...TYPES.map((t) => ({ value: t, label: TYPE_LABEL[t] }))]}
        />
        <Select
          aria-label="TLS"
          className="w-[calc(50%-6px)] sm:w-44"
          value={f.tls}
          onValueChange={(v) => set("tls", v)}
          items={[
            { value: "", label: "All TLS states" },
            { value: "problems", label: `TLS problems (${tlsCounts.problems})` },
            { value: "any", label: `TLS findings (${tlsCounts.any})` },
          ]}
        />
        {tagOptions.length > 0 && (
          <Combobox
            aria-label="Tags"
            className="w-[calc(50%-6px)] sm:w-40"
            multiple
            value={f.tags}
            onValueChange={(v) => set("tag", v as string[])}
            items={tagOptions.map((t) => ({ value: t.name, label: t.name }))}
            placeholder="All tags"
          />
        )}
        <Select
          aria-label="Group by"
          className="w-[calc(50%-6px)] sm:w-44"
          value={f.group}
          onValueChange={(v) => set("group", v)}
          items={[
            { value: "group", label: "Group: groups" },
            { value: "project", label: "Group: project" },
            { value: "tag", label: "Group: tag" },
            { value: "none", label: "Group: none" },
          ]}
        />
        <Select
          aria-label="Sort"
          className="w-[calc(50%-6px)] sm:w-40"
          value={f.sort}
          onValueChange={(v) => set("sort", v)}
          items={[
            { value: "status", label: "Sort: status" },
            { value: "name", label: "Sort: name" },
            { value: "uptime", label: "Sort: lowest uptime" },
            { value: "response", label: "Sort: slowest" },
            { value: "recent", label: "Sort: latest change" },
          ]}
        />
      </FilterBar>
      {act.error && <Alert tone="danger">{act.error.message}</Alert>}
      {canManage && (
        <SelectionBar count={selected.size} onClear={() => setSelected(new Set())} label="selected">
          <Button size="sm" onClick={() => void bulk("pause")} loading={act.running === "pause"}>
            <Pause aria-hidden size={16} /> Pause
          </Button>
          <Button size="sm" onClick={() => void bulk("resume")} loading={act.running === "resume"}>
            <Play aria-hidden size={16} /> Resume
          </Button>
          <Button size="sm" onClick={() => void bulk("check")} loading={act.running === "check"}>
            <RefreshCw aria-hidden size={16} /> Check now
          </Button>
          <Button size="sm" onClick={() => setEditing(true)}>
            <Pencil aria-hidden size={16} /> Edit settings
          </Button>
          <Button size="sm" onClick={() => setChannelAction("add_channels")}>
            <BellPlus aria-hidden size={16} /> Add channels
          </Button>
          <Button size="sm" onClick={() => setChannelAction("remove_channels")}>
            <BellMinus aria-hidden size={16} /> Remove channels
          </Button>
          <Button size="sm" variant="danger" onClick={() => setConfirm(true)}>
            <Trash2 aria-hidden size={16} /> Delete
          </Button>
        </SelectionBar>
      )}
      <Panel flush>
        {res.error && res.data && (
          <div className="p-4 pb-0">
            <LoadError title="Could not refresh monitors" error={res.error} retry={res.reload} />
          </div>
        )}
        {res.error && !res.data ? (
          <div className="p-4">
            <LoadError title="Could not load monitors" error={res.error} retry={res.reload} />
          </div>
        ) : res.state === "loading" ? (
          <div className="flex flex-col gap-3 p-4" aria-label="Loading monitors">
            {[1, 2, 3].map((i) => (
              <Skeleton key={i} />
            ))}
          </div>
        ) : all.length === 0 ? (
          // No monitors yet: what the list will look like (the integration prompt's baseline), the setup in front.
          <SetupOverlay
            active
            href={u.href("/connect")}
            prompt={canManage ? async () => (await import("./connect")).integrationPrompt(window.location.origin) : undefined}
            title="No monitors yet"
            description="Check your website, health endpoint, certificates, DNS and cron jobs. Start with a monitor file from your AI assistant, or add monitors by hand."
          >
            <ul className="m-0 min-h-80 list-none p-0">
              {EXAMPLES.map((m) => (
                <MonitorRow key={m.id} m={m} href="" selectable={false} selected={false} onToggle={() => {}} onTag={() => {}} onOpen={() => {}} />
              ))}
            </ul>
          </SetupOverlay>
        ) : secs.length === 0 ? (
          <EmptyState
            title={filtered ? "No matching monitors" : "No monitors yet"}
            description={filtered ? "Try a different filter or clear the search." : "Check a website, API, port, DNS record, certificate, database or a cron job's pushes."}
            action={
              !filtered && canManage ? (
                <ButtonLink href={u.href("/monitors/new")} variant="primary">
                  <Plus aria-hidden size={16} /> New monitor
                </ButtonLink>
              ) : undefined
            }
          />
        ) : (
          <div ref={listRef}>
            {canManage && (
              <div className="flex items-center gap-3 border-b border-line bg-surface-2 px-4 py-2 text-sm text-ink-2">
                <Checkbox
                  label={`Select all ${visibleIds.length} shown`}
                  checked={visibleIds.length > 0 && visibleIds.every((id) => selected.has(id))}
                  onCheckedChange={(v) => setSelected(v ? new Set(visibleIds) : new Set())}
                />
                <span className="ml-auto hidden sm:inline">↑ ↓ move between monitors, x selects</span>
              </div>
            )}
            {secs.map((s) => {
              const closed = collapsed.has(s.key);
              return (
                <section key={s.key || "rest"} aria-label={s.title || "Monitors"}>
                  {s.title && (
                    <div className="flex flex-wrap items-center gap-2 border-b border-line bg-surface-2 px-4 py-2">
                      <button
                        type="button"
                        aria-expanded={!closed}
                        onClick={() =>
                          setCollapsed((c) => {
                            const n = new Set(c);
                            if (n.has(s.key)) n.delete(s.key);
                            else n.add(s.key);
                            return n;
                          })
                        }
                        className="inline-flex min-w-0 items-center gap-1 font-semibold"
                      >
                        {closed ? <ChevronRight aria-hidden size={16} /> : <ChevronDown aria-hidden size={16} />}
                        <span className="truncate" title={s.title}>{s.title}</span>
                        <span className="text-sm font-normal text-ink-2">({s.rows.length})</span>
                      </button>
                      {s.group && <StatusBadge status={shownStatus(s.group)} />}
                      {s.group && (
                        <Link to={u.href(`/monitors/${s.group.id}`)} className={`ml-auto text-sm ${textLink}`}>
                          Open group
                        </Link>
                      )}
                    </div>
                  )}
                  {!closed && (
                    <ul className="m-0 list-none p-0">
                      {s.rows.map((m) => (
                        <MonitorRow
                          key={m.id}
                          m={m}
                          href={u.href(`/monitors/${m.id}`)}
                          projectHref={u.project ? undefined : `/${u.org.slug}/uptime?project=${encodeURIComponent(m.project)}`}
                          selectable={canSelect(m)}
                          selected={selected.has(m.id)}
                          onToggle={toggle}
                          onTag={addTag}
                          onOpen={open}
                        />
                      ))}
                    </ul>
                  )}
                </section>
              );
            })}
          </div>
        )}
      </Panel>
      <p className="m-0 text-sm text-ink-2">
        {shown.length} of {all.length} monitors shown.{" "}
        {filtered && (
          <Link to={u.href("")} className={textLink}>
            Clear filters
          </Link>
        )}
      </p>
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title={`Delete ${selected.size} monitors?`}
        description="Their checks stop, and their incidents, statistics and status page entries are deleted."
        confirmLabel="Delete monitors"
        onConfirm={() => bulk("delete")}
      />
      {importing && <ImportDialog onClose={() => setImporting(false)} onDone={res.reload} />}
      {editing && <BulkSettingsDialog ids={[...selected]} apiBase={u.apiBase} tags={tagOptions.map((t) => t.name)} onClose={() => setEditing(false)} onDone={res.reload} />}
      {channelAction && (
        <BulkChannelsDialog action={channelAction} ids={[...selected]} apiBase={u.apiBase} onClose={() => setChannelAction(null)} onDone={res.reload} />
      )}
    </div>
  );
}

/** Memoized: typing in the search, selecting or collapsing re-renders only the rows that change (each has a heartbeat bar and sparkline). */
const MonitorRow = memo(function MonitorRow(p: {
  m: Monitor;
  href: string;
  projectHref?: string; // unfiltered: the list filtered by the row's project
  selectable: boolean;
  selected: boolean;
  onToggle: (id: string) => void;
  onTag: (t: string) => void;
  onOpen: (href: string) => void;
}) {
  const { m, href } = p;
  const beats = m.beats ?? [];
  const spark = beats.map((b) => b.ms).filter((x): x is number => x !== null);
  return (
    <li
      className={`grid cursor-pointer grid-cols-[auto_minmax(0,1fr)] items-center gap-x-3 gap-y-2 border-b border-line px-4 py-3 hover:bg-surface-2 lg:grid-cols-[auto_minmax(0,1.4fr)_4.5rem_minmax(0,1fr)_15rem] ${p.selected ? "bg-accent-soft" : ""}`}
      onClick={(e) => {
        if ((e.target as HTMLElement).closest("a,button,input,label,[role=checkbox]") || window.getSelection()?.toString()) return;
        p.onOpen(href);
      }}
    >
      <span className="flex w-5 items-center">{p.selectable && <Checkbox aria-label={`Select ${m.name}`} checked={p.selected} onCheckedChange={() => p.onToggle(m.id)} />}</span>
      <span className="flex min-w-0 flex-col gap-1">
        <span className="flex min-w-0 flex-wrap items-center gap-2">
          <StatusBadge status={shownStatus(m)} />
          {m.inMaintenance && <StatusBadge status="maintenance" />}
          <Link to={href} data-row-link={m.id} className="min-w-0 truncate font-semibold hover:underline" title={m.name}>
            {m.name}
          </Link>
          <TLSBadge m={m} />
          {m.tags.map((t) => (
            <TagPill key={t.name} tag={t} onClick={() => p.onTag(t.name)} />
          ))}
        </span>
        <span className="truncate text-sm text-ink-2" title={m.target}>
          {TYPE_LABEL[m.type]} · {m.target}
          {p.projectHref && (
            <>
              {" · "}
              <Link to={p.projectHref} className="hover:underline" title={`Monitors of project ${m.project}`}>
                {m.project}
              </Link>
            </>
          )}
        </span>
      </span>
      <span className="col-start-2 text-sm tabular-nums lg:col-start-auto lg:text-right" title="Uptime, last 24 hours">
        <span className="text-ink-2 lg:hidden">Uptime 24h </span>
        {m.type === "group" ? "–" : fmtPct(m.uptime24h)}
      </span>
      <span className="col-start-2 min-w-0 lg:col-start-auto">
        {m.type !== "group" && <HeartbeatBar beats={beats} label={`${m.name}, recent checks`} slots={40} height={22} />}
      </span>
      <span className="col-start-2 flex items-center gap-2 lg:col-start-auto lg:justify-end">
        {/* Sparkline last: the column is right-aligned, so it stays in place whether a cert badge shows or not. */}
        <CertBadge expires={m.tlsExpiresAt} />
        {/* Room for four digits ("9,870 ms"), so 20 ms and 9870 ms take the same width. */}
        <span className="min-w-[8ch] text-right text-sm whitespace-nowrap tabular-nums text-ink-2">{fmtMs(m.lastResponseMs)}</span>
        {spark.length > 1 && <Sparkline data={spark} width={64} height={20} label={`${m.name} response times, latest ${fmtMs(m.lastResponseMs)}`} />}
      </span>
    </li>
  );
});

/** Placeholder rows behind the setup of an empty list: only the fields MonitorRow reads. */
const EXAMPLES = (
  [
    ["Website", "http", "https://example.com/"],
    ["API health", "http", "https://example.com/api/health"],
    ["DNS example.com", "dns", "example.com A"],
    ["Nightly backup", "heartbeat", "push"],
  ] as const
).map(([name, type, target]): Partial<Monitor> => ({ id: name, name, type, target, project: "", tags: [], status: "pending", paused: false, inMaintenance: false, beats: [], uptime24h: null, lastResponseMs: null, tlsExpiresAt: null })) as Monitor[];

/** Old /heartbeats links: the list filtered to push monitors. */
export function HeartbeatsPage() {
  const u = useUptime();
  return <Navigate to={u.href("", { type: "heartbeat" })} replace />;
}

/** A monitor's TLS findings in the list: red for a problem, yellow for notices; the messages on hover. */
function TLSBadge({ m }: { m: Monitor }) {
  const f = m.tlsFindings;
  if (!f?.length) return null;
  return (
    <span title={f.map((x) => x.message).join("\n")}>
      <Badge tone={f.some((x) => x.level === "problem") ? "danger" : "warn"}>TLS</Badge>
    </span>
  );
}
