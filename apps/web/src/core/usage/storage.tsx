// SPDX-License-Identifier: AGPL-3.0-only

import { Alert } from "@a31labs/rax/alert";
import { BarList } from "@a31labs/rax/bar-list";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useApi } from "@/kernel/data";
import { TimeBars, type BarSeries } from "@/kernel/time-bars";
import { PRODUCTS, fmtBytes } from "./lib";

type Storage = {
  database: number;
  modules: { id: string; label: string; bytes: number }[];
  tables: { name: string; bytes: number }[];
  days: DayBytes[];
  history: DayBytes[]; // recorded daily; "pg_catalog" is the rest of the database
};
type DayBytes = { day: string; module: string; bytes: number };

const SERIES: BarSeries[] = [...PRODUCTS.map((p, i) => ({ key: p.id, label: p.label, color: (i + 1) as 1 | 2 | 3 | 4 })), { key: "other", label: "Everything else", color: 5 }];

/** One bar per day; what is no product is "Everything else". Only the series that occur, so a product keeps its color in both charts. */
function perDay(list: DayBytes[]) {
  const days = new Map<string, { t: string } & Record<string, string | number>>();
  const seen = new Set<string>();
  for (const d of list) {
    const key = SERIES.some((s) => s.key === d.module) ? d.module : "other";
    const row = days.get(d.day) ?? { t: d.day };
    row[key] = Number(row[key] ?? 0) + d.bytes;
    days.set(d.day, row);
    seen.add(key);
  }
  return { rows: [...days.values()], series: SERIES.filter((s) => seen.has(s.key)) };
}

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
  const { rows, series } = perDay(data.days);
  const history = perDay(data.history);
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
      {history.rows.length > 0 && (
        <section className="flex flex-col gap-2">
          <h3 className="font-semibold">Size over time</h3>
          <TimeBars
            rows={history.rows}
            series={history.series}
            interval={86400}
            label={`Database size over time: ${history.rows.length} ${history.rows.length === 1 ? "day" : "days"} recorded`}
            caption="The size of the whole database, recorded every day (UTC) and kept for a year. It starts on the day this instance first ran a version that records it."
            format={fmtBytes}
            legend
          />
        </section>
      )}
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
