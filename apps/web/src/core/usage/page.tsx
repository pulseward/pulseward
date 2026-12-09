// SPDX-License-Identifier: AGPL-3.0-only

import { Alert } from "@a31labs/rax/alert";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Panel } from "@a31labs/rax/panel";
import { Progress } from "@a31labs/rax/progress";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Link } from "react-router";
import { orgPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { textLink } from "@/kernel/entity-link";
import { PRODUCTS, fmtAmount, fmtMonth, share, shareTone, type OrgUsage, type Product, type UsageRow } from "./lib";

type Totals = Record<Product, number> & { checks: number };
const zero = (): Totals => ({ errors: 0, observe: 0, security: 0, uptime: 0, checks: 0 });

/** Adds counter rows to totals: uptime counters are checks run (informational), not monitors. */
function add(t: Totals, r: UsageRow) {
  if (r.module === "uptime") {
    if (r.unit === "checks") t.checks += r.value;
    else t.uptime += r.value;
  } else if (r.module in t) t[r.module as Product] += r.value;
}

/** /:org/settings/usage: this month against the limits, then per project and per month. */
export function UsagePage() {
  const { org } = useTenant();
  const res = useApi<OrgUsage>(`${orgPath(org.slug)}/usage?months=6`);
  const data = res.data;
  if (!data) return res.state === "error" ? <Alert tone="danger">{res.error?.message}</Alert> : <Skeleton width="100%" className="h-64" />;

  const byProject = new Map<string, Totals>();
  const byMonth = new Map<string, Totals>();
  for (const r of data.rows) {
    if (!byMonth.has(r.month)) byMonth.set(r.month, zero());
    add(byMonth.get(r.month)!, r);
    if (r.month !== data.month) continue;
    if (!byProject.has(r.projectId)) byProject.set(r.projectId, zero());
    add(byProject.get(r.projectId)!, r);
  }
  for (const g of data.gauges) {
    if (!byProject.has(g.projectId)) byProject.set(g.projectId, zero());
    add(byProject.get(g.projectId)!, g);
  }
  const names = new Map(data.projects.map((p) => [p.id, p]));
  const projectRows = [...byProject.entries()].map(([id, t]) => ({ id, name: names.get(id)?.name ?? "Deleted project", slug: names.get(id)?.slug, ...t }));
  const monthRows = [...byMonth.entries()].map(([month, t]) => ({ month, ...t }));

  const num = (p: Product | "checks", label: string) => ({
    id: p,
    header: label,
    cell: (r: Totals) => (p === "checks" ? r.checks.toLocaleString() : fmtAmount(p, r[p])),
    sortValue: (r: Totals) => r[p],
    firstSort: "desc" as const,
    hideable: true,
  });
  const amounts = [num("errors", "Error events"), num("observe", "Logs, traces, metrics"), num("security", "Security events")];
  type ProjectRow = (typeof projectRows)[number];
  type MonthRow = (typeof monthRows)[number];
  const projectColumns: Column<ProjectRow>[] = [
    { id: "project", header: "Project", cell: (r) => (r.slug ? <Link to={`/${org.slug}/settings/usage/${r.slug}`} className={textLink}>{r.name}</Link> : r.name), sortValue: (r) => r.name },
    ...amounts,
    num("uptime", "Monitors"),
    num("checks", "Checks run"),
  ];
  const monthColumns: Column<MonthRow>[] = [
    { id: "month", header: "Month", cell: (r) => fmtMonth(r.month), sortValue: (r) => r.month, firstSort: "desc" },
    ...amounts,
    num("checks", "Checks run"),
  ];

  return (
    <div className="flex flex-col gap-6">
      <Panel
        title={`This month: ${fmtMonth(data.month)}`}
        description="Months are calendar months in UTC. Limits and retention are set by the administrator of this Pulseward instance; once a monthly limit is reached, new data is refused until the next month."
      >
        <div className="grid gap-6 sm:grid-cols-2">
          {PRODUCTS.map((p) => {
            const l = data.limits[p.id];
            const used = data.used[p.id];
            const s = share(used, l);
            return (
              <div key={p.id} className="flex flex-col gap-2">
                {s === null ? (
                  <div className="flex flex-col gap-1">
                    <span className="font-medium">{p.label}</span>
                    <span className="text-ink-2">
                      {fmtAmount(p.id, used)} {p.id === "uptime" ? "monitors" : "this month"}, no limit
                    </span>
                  </div>
                ) : (
                  <Progress
                    label={p.label}
                    value={Math.min(used, l.quota!)}
                    max={Math.max(l.quota!, 1)}
                    valueLabel={`${fmtAmount(p.id, used)} of ${fmtAmount(p.id, l.quota!)}${p.id === "uptime" ? " monitors" : ""}`}
                    tone={shareTone(s)}
                  />
                )}
                {l.retentionDays !== null && <span className="text-sm text-ink-2">Data kept {l.retentionDays} days</span>}
              </div>
            );
          })}
        </div>
      </Panel>
      <DataTable
        label="Usage by project this month"
        title="By project, this month"
        rows={projectRows}
        columns={projectColumns}
        getRowId={(r) => r.id}
        empty={{ title: "No usage this month yet" }}
      />
      <DataTable
        label="Usage by month"
        title="By month"
        description="The last six months."
        rows={monthRows}
        columns={monthColumns}
        getRowId={(r) => r.month}
        empty={{ title: "No usage yet" }}
      />
    </div>
  );
}
