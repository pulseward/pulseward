// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate } from "react-router";
import { Network } from "lucide-react";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { md, CopyForAI } from "@/kernel/copy-for-ai";
import { FilterLink, fmt, fmtDuration, fmtPercent, LoadError, TimeRangePicker, useApi, useObserve } from "./lib";
import { SavedViews } from "./views";
import type { MapEdge, MapNode, ServiceMap } from "./types";

const NODE_W = 196;
const NODE_H = 58;
const COL_GAP = 96;
const ROW_GAP = 28;

/** Layered layout: a service's column is its longest call path from a root (cycles are cut). */
export function layout(nodes: MapNode[], edges: MapEdge[]) {
  const names = [...new Set([...nodes.map((n) => n.name), ...edges.flatMap((e) => [e.source, e.target])])];
  const depth = new Map(names.map((n) => [n, 0]));
  for (let i = 0; i < names.length; i++) {
    let changed = false;
    for (const e of edges) {
      const d = depth.get(e.source)! + 1;
      if (d > depth.get(e.target)! && d < names.length) {
        depth.set(e.target, d);
        changed = true;
      }
    }
    if (!changed) break;
  }
  const cols: string[][] = [];
  for (const n of names) (cols[depth.get(n)!] ??= []).push(n);
  const pos = new Map<string, { x: number; y: number }>();
  cols.forEach((col, c) => col.forEach((n, r) => pos.set(n, { x: c * (NODE_W + COL_GAP), y: r * (NODE_H + ROW_GAP) })));
  const width = Math.max(1, cols.length) * (NODE_W + COL_GAP) - COL_GAP;
  const height = Math.max(1, ...cols.map((c) => c.length)) * (NODE_H + ROW_GAP) - ROW_GAP;
  return { pos, width, height, names };
}

export function serviceMapMarkdown(m: ServiceMap, from: string, to: string) {
  return md.join(
    `A service dependency map from Pulseward Observe (OpenTelemetry traces), ${from} to ${to}. Please point out risky dependencies, error hotspots and slow calls.`,
    md.table(
      ["Caller", "Callee", "Calls", "Errors", "p95"],
      m.edges.map((e) => [e.source, e.target, fmt(e.calls), fmt(e.errors), fmtDuration(e.p95Ms)]),
    ),
  );
}

/** Calls between services, derived from spans whose parent belongs to another service. */
export function ServiceMapPage() {
  const o = useObserve();
  const navigate = useNavigate();
  const res = useApi<ServiceMap>(o.api("/servicemap"));
  const m = res.stale;
  const columns: Column<MapEdge>[] = [
    {
      id: "source",
      header: "Caller",
      sortValue: (e) => e.source,
      cell: (e) => <FilterLink to={o.href(`/services/${encodeURIComponent(e.source)}`)}>{e.source}</FilterLink>,
    },
    {
      id: "target",
      header: "Callee", hideable: true,
      sortValue: (e) => e.target,
      cell: (e) => <FilterLink to={o.href(`/services/${encodeURIComponent(e.target)}`)}>{e.target}</FilterLink>,
    },
    {
      id: "calls",
      header: "Calls", hideable: true,
      numeric: true,
      sortValue: (e) => e.calls,
      firstSort: "desc",
      cell: (e) => fmt(e.calls),
    },
    {
      id: "errors",
      header: "Errors", hideable: true,
      numeric: true,
      sortValue: (e) => e.errors,
      firstSort: "desc",
      cell: (e) =>
        e.errors ? (
          <FilterLink to={o.href("/traces", { service: e.target, status: "error" })}>{`${fmt(e.errors)} (${fmtPercent(e.errors / e.calls)})`}</FilterLink>
        ) : (
          "0"
        ),
    },
    {
      id: "p95",
      header: "p95", hideable: true,
      numeric: true,
      sortValue: (e) => e.p95Ms,
      firstSort: "desc",
      cell: (e) => fmtDuration(e.p95Ms),
    },
  ];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Network />}
        title="Service map"
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <SavedViews page="servicemap" />
            {m && <CopyForAI getText={() => serviceMapMarkdown(m, o.range.from, o.range.to)} />}
          </div>
        }
      />
      <TimeRangePicker range={o.range} />
      {res.error && <LoadError title="Could not load the service map" error={res.error} retry={res.reload} />}
      <Panel icon={<Network />} title="Dependencies" description="Arrows point from caller to callee; red ones carry errors. Select a service to open it.">
        {!m ? (
          res.error ? <p className="m-0 text-sm text-ink-2">The map could not be loaded.</p> : <Skeleton width="100%" className="h-[240px]" />
        ) : m.nodes.length === 0 && m.edges.length === 0 ? (
          <EmptyState title="No spans in this range" description="The map appears once services send traces." />
        ) : (
          <MapGraph map={m} href={(n) => o.href(`/services/${encodeURIComponent(n)}`)} />
        )}
      </Panel>
      <DataTable
        label="Calls between services"
        title="Calls"
        rows={m?.edges ?? []}
        columns={columns}
        getRowId={(e) => `${e.source}>${e.target}`}
        state={m ? "ready" : res.state}
        pageSize={100}
        rowHref={(e) => o.href("/traces", { service: e.target })}
        onRowNavigate={(h) => navigate(h)}
        empty={{
          title: "No calls between services",
          description: "Calls show up when a span's parent belongs to another service (propagated trace context).",
        }}
      />
    </div>
  );
}

function MapGraph({ map, href }: { map: ServiceMap; href: (name: string) => string }) {
  const navigate = useNavigate();
  const { pos, width, height, names } = layout(map.nodes, map.edges);
  const byName = new Map(map.nodes.map((n) => [n.name, n]));
  const pad = 8;
  return (
    <div className="overflow-x-auto">
      <svg
        role="group"
        aria-label={`Service map: ${names.length} services, ${map.edges.length} dependencies`}
        width={width + pad * 2}
        height={height + pad * 2}
        className="block"
      >
        <defs>
          <marker id="pw-arrow" viewBox="0 0 10 10" refX="10" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
            <path d="M0,0 L10,5 L0,10 z" fill="var(--rax-ink-3)" />
          </marker>
          <marker id="pw-arrow-err" viewBox="0 0 10 10" refX="10" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
            <path d="M0,0 L10,5 L0,10 z" fill="var(--rax-danger)" />
          </marker>
        </defs>
        <g transform={`translate(${pad},${pad})`}>
          {map.edges.map((e) => {
            const a = pos.get(e.source)!;
            const b = pos.get(e.target)!;
            const back = b.x <= a.x;
            const x1 = a.x + (back ? 0 : NODE_W);
            const x2 = b.x + (back ? NODE_W : 0);
            const y1 = a.y + NODE_H / 2;
            const y2 = b.y + NODE_H / 2;
            const mid = (x1 + x2) / 2;
            const err = e.errors > 0;
            return (
              <g key={`${e.source}>${e.target}`}>
                <title>{`${e.source} → ${e.target}: ${fmt(e.calls)} calls, ${fmt(e.errors)} errors, p95 ${fmtDuration(e.p95Ms)}`}</title>
                <path
                  d={`M${x1},${y1} C${mid},${y1} ${mid},${y2} ${x2},${y2}`}
                  fill="none"
                  stroke={err ? "var(--rax-danger)" : "var(--rax-ink-3)"}
                  strokeWidth={1.5}
                  markerEnd={`url(#${err ? "pw-arrow-err" : "pw-arrow"})`}
                />
                <text x={mid} y={(y1 + y2) / 2 - 4} textAnchor="middle" fontSize="14" fill="var(--rax-ink-2)">
                  {fmt(e.calls)}
                </text>
              </g>
            );
          })}
          {names.map((n) => {
            const p = pos.get(n)!;
            const node = byName.get(n);
            const err = (node?.errors ?? 0) > 0;
            return (
              <a
                key={n}
                href={href(n)}
                onClick={(ev) => {
                  ev.preventDefault();
                  navigate(href(n));
                }}
                aria-label={`Service ${n}`}
              >
                <title>{n}</title>
                <rect
                  x={p.x}
                  y={p.y}
                  width={NODE_W}
                  height={NODE_H}
                  rx={8}
                  fill="var(--rax-surface-2)"
                  stroke={err ? "var(--rax-danger)" : "var(--rax-line-strong)"}
                />
                <text x={p.x + 10} y={p.y + 23} fontSize="14" fontWeight={600} fill="var(--rax-ink)">
                  {n.length > 20 ? `${n.slice(0, 19)}…` : n}
                </text>
                <text x={p.x + 10} y={p.y + 44} fontSize="14" fill="var(--rax-ink-2)">
                  {node && node.requests ? `${fmt(node.requests)} req · ${fmtPercent(node.errors / node.requests)} err` : "no requests"}
                </text>
              </a>
            );
          })}
        </g>
      </svg>
    </div>
  );
}
