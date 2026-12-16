// SPDX-License-Identifier: AGPL-3.0-only

import { useContext } from "react";
import { Link } from "react-router";
import { orgPath } from "@/kernel/api";
import { TenantCtx } from "@/kernel/context";
import { useApi, usePoll } from "@/kernel/data";
import { HeartbeatBar, shownStatus } from "./lib";
import type { Monitor } from "./types";

const ORDER = ["down", "degraded", "pending", "up", "paused"];
const SQUARE: Record<string, string> = { down: "bg-danger", degraded: "bg-warn", up: "bg-ok" };
/** Rows that fit the panel's chart height (about 140px); more monitors show as squares. */
export const MAX_ROWS = 5;
/** Squares that fit; the rest is a "+N more" link (problems sort first, so they always show). */
const MAX_SQUARES = 120;

type Section = { key: string; title: string; project: string; rows: Monitor[] };

/**
 * Splits the monitors into "<project>" (not in a group) and "<project> - <group>" sections, ungrouped
 * first within a project. With a project filter the project is left out of the titles.
 */
export function summarySections(all: Monitor[], filtered: boolean, projectName: (slug: string) => string): Section[] {
  const groups = new Map(all.filter((m) => m.type === "group").map((g) => [g.id, g.name]));
  const by = new Map<string, Section & { group: string }>();
  for (const m of all) {
    if (m.type === "group") continue;
    const group = (m.parentId && groups.get(m.parentId)) || "";
    const key = `${m.project}\u0000${group}`;
    const s = by.get(key);
    if (s) s.rows.push(m);
    else {
      const title = filtered ? group : group ? `${projectName(m.project)} - ${group}` : projectName(m.project);
      by.set(key, { key, title, project: m.project, group, rows: [m] });
    }
  }
  return [...by.values()].sort((a, b) => projectName(a.project).localeCompare(projectName(b.project)) || a.group.localeCompare(b.group));
}

/** The overview panel's picture (ModuleDef.SummaryView): each monitor with its recent checks, compact when many. */
export function MonitorsSummary({ org, project }: { org: string; project: string | null }) {
  const projects = useContext(TenantCtx)?.projects;
  const res = useApi<{ monitors: Monitor[] }>(`${orgPath(org)}/uptime/monitors${project ? `?project=${encodeURIComponent(project)}` : ""}`);
  usePoll(res.reload);
  const monitors = (res.data?.monitors ?? [])
    .filter((m) => m.type !== "group")
    .sort((a, b) => ORDER.indexOf(shownStatus(a)) - ORDER.indexOf(shownStatus(b)) || a.name.localeCompare(b.name));
  if (!res.data) return <div className="h-[140px]" />;
  const href = (m: Monitor) => `/${org}/uptime/monitors/${m.id}?project=${encodeURIComponent(m.project)}`;
  const label = (m: Monitor) => `${m.name}: ${shownStatus(m)}`;
  const groups = res.data.monitors.filter((m) => m.type === "group");
  const secs = summarySections([...groups, ...monitors], project !== null, (slug) => projects?.find((p) => p.slug === slug)?.name ?? slug);
  const heading = (s: Section) =>
    s.title && (
      <Link to={`/${org}/uptime?project=${encodeURIComponent(s.project)}`} className="block truncate text-xs text-ink-2 hover:underline">
        {s.title}
      </Link>
    );
  // Sections side by side from sm; a single section keeps the full width.
  const cols = secs.length > 1 ? "grid gap-x-6 gap-y-2 sm:grid-cols-2" : "flex flex-col gap-2";

  if (monitors.length <= MAX_ROWS)
    return (
      <div className={cols}>
        {secs.map((s) => (
          <section key={s.key} className="flex flex-col gap-1">
            {heading(s)}
            <ul className="m-0 flex list-none flex-col gap-2 p-0">
              {s.rows.map((m) => (
                <li key={m.id} className="grid grid-cols-[minmax(0,10rem)_1fr] items-center gap-3">
                  <Link to={href(m)} className="truncate text-sm text-ink hover:underline" title={label(m)}>
                    {m.name}
                  </Link>
                  <HeartbeatBar beats={m.beats ?? []} slots={30} height={14} label={m.name} />
                </li>
              ))}
            </ul>
          </section>
        ))}
      </div>
    );

  const problems = monitors.filter((m) => !m.paused && (m.status === "down" || m.status === "degraded"));
  // ponytail: the square cap goes to sections in order, so a late section may lose squares; its problems are named above.
  const shownSecs: Section[] = [];
  let shownCount = 0;
  for (const s of secs) {
    const rows = s.rows.slice(0, MAX_SQUARES - shownCount);
    if (rows.length) shownSecs.push({ ...s, rows });
    shownCount += rows.length;
  }
  return (
    <div className="flex flex-col gap-2">
      {problems.length > 0 && (
        <p className="m-0 text-sm text-ink-2">
          {problems.slice(0, 3).map((m, i) => (
            <span key={m.id}>
              {i > 0 && ", "}
              <Link to={href(m)} className={m.status === "down" ? "text-danger-ink hover:underline" : "text-warn-ink hover:underline"}>
                {m.name}
              </Link>{" "}
              ({m.status})
            </span>
          ))}
          {problems.length > 3 && (
            <>
              {" "}
              <Link to={`/${org}/uptime?status=down,degraded${project ? `&project=${encodeURIComponent(project)}` : ""}`} className="hover:underline">
                +{problems.length - 3} more
              </Link>
            </>
          )}
        </p>
      )}
      <div className={cols}>
        {shownSecs.map((s) => (
          <section key={s.key} className="flex flex-col gap-1">
            {heading(s)}
            <ul className="m-0 flex list-none flex-wrap gap-1 p-0" aria-label={s.title ? `${s.title}: monitors by status` : "Monitors by status"}>
              {s.rows.map((m) => (
                <li key={m.id}>
                  {/* Touch screens get a 24px hit area around the 14px square. */}
                  <Link to={href(m)} title={label(m)} aria-label={label(m)} className="flex items-center justify-center pointer-coarse:size-6">
                    <span className={`block size-3.5 rounded-[3px] ${m.paused ? "bg-surface-3" : (SQUARE[m.status] ?? "bg-surface-3")}`} />
                  </Link>
                </li>
              ))}
            </ul>
          </section>
        ))}
      </div>
      {monitors.length > shownCount && (
        <Link to={`/${org}/uptime${project ? `?project=${encodeURIComponent(project)}` : ""}`} className="text-sm text-ink-2 hover:underline">
          +{monitors.length - shownCount} more monitors
        </Link>
      )}
    </div>
  );
}
