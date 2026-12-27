// SPDX-License-Identifier: AGPL-3.0-only

import { Alert } from "@a31labs/rax/alert";
import { BarList } from "@a31labs/rax/bar-list";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useApi } from "@/kernel/data";
import { TimeBars, type BarSeries } from "@/kernel/time-bars";
import { fmtBytes } from "./lib";

type Storage = {
  database: number;
  modules: { id: string; label: string; bytes: number }[];
  tables: { name: string; bytes: number }[];
  days: { day: string; module: string; bytes: number }[];
};

/** Instance admin page: what the whole database occupies, by product, by table and by day of the data. */
export function StoragePanel() {
  const res = useApi<Storage>("/api/v1/usage/admin/storage");
  const data = res.data;
  return (
    <Panel
      title={data ? `Database: ${fmtBytes(data.database)}` : "Database"}
      description="Disk space of all organizations together, indexes included. Space freed by deleting single rows stays with its table until new rows fill it."
    >
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      {!data && !res.error && <Skeleton width="100%" className="h-64" />}
      {data && <Sizes data={data} />}
    </Panel>
  );
}

function Sizes({ data }: { data: Storage }) {
  const system = data.database - data.modules.reduce((n, m) => n + m.bytes, 0);
  const label = (id: string) => data.modules.find((m) => m.id === id)?.label ?? id;
  const series: BarSeries[] = [...new Set(data.days.map((d) => d.module))].sort().map((id, i) => ({ key: id, label: label(id), color: ((i % 6) + 1) as 1 | 2 | 3 | 4 | 5 | 6 }));
  const byDay = new Map<string, { t: string } & Record<string, string | number>>();
  for (const d of data.days) byDay.set(d.day, { ...(byDay.get(d.day) ?? { t: d.day }), [d.module]: d.bytes });
  const rows = [...byDay.values()];
  const total = data.days.reduce((n, d) => n + d.bytes, 0);
  return (
    <div className="flex flex-col gap-6">
      <div className="grid gap-6 lg:grid-cols-2">
        <section className="flex min-w-0 flex-col gap-2">
          <h3 className="font-semibold">By product</h3>
          <BarList
            label="Database size by product"
            format={fmtBytes}
            showShare
            limit={6}
            total={data.database}
            items={[...data.modules.map((m) => ({ label: m.label, value: m.bytes })), { label: "PostgreSQL itself", value: Math.max(system, 0) }].sort((a, b) => b.value - a.value)}
          />
        </section>
        <section className="flex min-w-0 flex-col gap-2">
          <h3 className="font-semibold">Biggest tables</h3>
          <BarList label="Biggest tables" format={fmtBytes} showShare limit={6} total={data.database} items={data.tables.map((t) => ({ label: <span className="font-mono">{t.name}</span>, value: t.bytes }))} />
        </section>
      </div>
      {rows.length > 0 && (
        <section className="flex flex-col gap-2">
          <h3 className="font-semibold">Stored per day</h3>
          <TimeBars
            rows={rows}
            series={series}
            interval={86400}
            label={`Stored per day: ${fmtBytes(total)} from ${rows.length} days`}
            caption="What each day's data (UTC, at most 90 days) occupies now: rising bars mean the database grows faster. Days past their retention are gone. Only data kept in daily partitions is shown; Errors is not."
            format={fmtBytes}
            legend={series.length > 1}
          />
        </section>
      )}
    </div>
  );
}
