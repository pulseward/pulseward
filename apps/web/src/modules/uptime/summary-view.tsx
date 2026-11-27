import { Link } from "react-router";
import { orgPath } from "@/kernel/api";
import { useApi } from "@/kernel/data";
import { HeartbeatBar, shownStatus } from "./lib";
import type { Monitor } from "./types";

const ORDER = ["down", "degraded", "pending", "up", "paused"];
const SQUARE: Record<string, string> = { down: "bg-danger", degraded: "bg-warn", up: "bg-ok" };
/** Rows that fit the panel's chart height (about 140px); more monitors show as squares. */
export const MAX_ROWS = 5;
/** Squares that fit; the rest is a "+N more" link (problems sort first, so they always show). */
const MAX_SQUARES = 120;

/** The overview panel's picture (ModuleDef.SummaryView): each monitor with its recent checks, compact when many. */
export function MonitorsSummary({ org, project }: { org: string; project: string | null }) {
  const res = useApi<{ monitors: Monitor[] }>(`${orgPath(org)}/uptime/monitors${project ? `?project=${encodeURIComponent(project)}` : ""}`);
  const monitors = (res.data?.monitors ?? [])
    .filter((m) => m.type !== "group")
    .sort((a, b) => ORDER.indexOf(shownStatus(a)) - ORDER.indexOf(shownStatus(b)) || a.name.localeCompare(b.name));
  if (!res.data) return <div className="h-[140px]" />;
  const href = (m: Monitor) => `/${org}/uptime/monitors/${m.id}?project=${encodeURIComponent(m.project)}`;
  const label = (m: Monitor) => `${m.name}: ${shownStatus(m)}`;

  if (monitors.length <= MAX_ROWS)
    return (
      <ul className="m-0 flex list-none flex-col gap-2 p-0">
        {monitors.map((m) => (
          <li key={m.id} className="grid grid-cols-[minmax(0,10rem)_1fr] items-center gap-3">
            <Link to={href(m)} className="truncate text-sm text-ink hover:underline" title={label(m)}>
              {m.name}
            </Link>
            <HeartbeatBar beats={m.beats ?? []} slots={30} height={14} label={m.name} />
          </li>
        ))}
      </ul>
    );

  const problems = monitors.filter((m) => !m.paused && (m.status === "down" || m.status === "degraded"));
  const shown = monitors.slice(0, MAX_SQUARES);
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
      <ul className="m-0 flex list-none flex-wrap gap-1 p-0" aria-label="Monitors by status">
        {shown.map((m) => (
          <li key={m.id}>
            {/* Touch screens get a 24px hit area around the 14px square. */}
            <Link to={href(m)} title={label(m)} aria-label={label(m)} className="flex items-center justify-center pointer-coarse:size-6">
              <span className={`block size-3.5 rounded-[3px] ${m.paused ? "bg-surface-3" : (SQUARE[m.status] ?? "bg-surface-3")}`} />
            </Link>
          </li>
        ))}
      </ul>
      {monitors.length > shown.length && (
        <Link to={`/${org}/uptime${project ? `?project=${encodeURIComponent(project)}` : ""}`} className="text-sm text-ink-2 hover:underline">
          +{monitors.length - shown.length} more monitors
        </Link>
      )}
    </div>
  );
}
