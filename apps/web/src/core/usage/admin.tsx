// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { NumberInput } from "@a31labs/rax/number-input";
import { api } from "@/kernel/api";
import { useAction, useApi } from "@/kernel/data";
import { numOrNull, numText } from "@/kernel/format";
import { PRODUCTS, SOURCE_MAPS, SOURCE_MAPS_DEFAULT_MIB, bytesToGb, bytesToMib, fmtAmount, fmtMonth, gbToBytes, mibToBytes, share, type Limits, type Product } from "./lib";

type AdminOrg = { id: string; slug: string; name: string; used: Record<Product, number>; limits: Limits };

/** Instance admin page: every organization with this month's usage and its limits and retention. */
export function OrgLimitsTable() {
  const res = useApi<{ month: string; orgs: AdminOrg[]; truncated: boolean }>("/api/v1/usage/admin/orgs");
  const [query, setQuery] = useState("");
  const [editing, setEditing] = useState<AdminOrg | null>(null);

  const usedCell = (p: Product) => (o: AdminOrg) => {
    const l = o.limits[p];
    const s = share(o.used[p], l);
    return (
      <span className={s !== null && s >= 1 ? "font-semibold text-danger-ink" : s !== null && s >= 0.8 ? "text-warn-ink" : undefined}>
        {fmtAmount(p, o.used[p])}
        {l.quota !== null && <span className="text-ink-2"> / {fmtAmount(p, l.quota)}</span>}
      </span>
    );
  };
  const columns: Column<AdminOrg>[] = [
    {
      id: "org",
      header: "Organization",
      cell: (o) => (
        <span className="flex min-w-0 flex-col">
          <span className="truncate">{o.name}</span>
          <span className="truncate font-mono text-sm text-ink-2">{o.slug}</span>
        </span>
      ),
      sortValue: (o) => o.name,
    },
    ...PRODUCTS.map((p) => ({
      id: p.id,
      header: p.label,
      cell: usedCell(p.id),
      sortValue: (o: AdminOrg) => o.used[p.id],
      firstSort: "desc" as const,
      hideable: true,
    })),
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (o) => (
        <div className="flex justify-end">
          <Button size="sm" variant="ghost" onClick={() => setEditing(o)}>
            Edit limits
          </Button>
        </div>
      ),
    },
  ];
  return (
    <>
      {res.data?.truncated && <Alert tone="warn">Showing the first 500 organizations by name.</Alert>}
      <DataTable
        label="Organizations"
        title="Organizations"
        description={`Usage in ${res.data ? fmtMonth(res.data.month) : "this month"} (UTC) against each organization's monthly limits. Empty limits are unlimited; retention can only shorten the instance's retention.`}
        rows={res.data?.orgs ?? []}
        columns={columns}
        getRowId={(o) => o.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        globalFilter={query}
        toolbar={<FilterBar query={query} onQueryChange={setQuery} placeholder="Search organizations" />}
      />
      {editing && (
        <LimitsDialog
          org={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            res.reload();
          }}
        />
      )}
    </>
  );
}

type Draft = Record<Product, { quota: string; retentionDays: string }>;

function LimitsDialog({ org, onClose, onSaved }: { org: AdminOrg; onClose: () => void; onSaved: () => void }) {
  const [draft, setDraft] = useState<Draft>(() => {
    const d = {} as Draft;
    for (const p of PRODUCTS) {
      const q = org.limits[p.id].quota;
      d[p.id] = { quota: q === null ? "" : String(p.id === "observe" ? bytesToGb(q) : q), retentionDays: numText(org.limits[p.id].retentionDays) };
    }
    return d;
  });
  const [maps, setMaps] = useState(() => {
    const q = org.limits[SOURCE_MAPS]?.quota;
    return q == null ? "" : String(bytesToMib(q));
  });
  const act = useAction();
  const set = (p: Product, k: "quota" | "retentionDays", v: number | null) => setDraft((d) => ({ ...d, [p]: { ...d[p], [k]: numText(v) } }));

  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      const limits = {} as Limits;
      for (const p of PRODUCTS) {
        const q = numOrNull(draft[p.id].quota);
        limits[p.id] = { quota: q === null ? null : p.id === "observe" ? gbToBytes(q) : q, retentionDays: numOrNull(draft[p.id].retentionDays) };
      }
      const m = numOrNull(maps);
      limits[SOURCE_MAPS] = { quota: m === null ? null : mibToBytes(m), retentionDays: null };
      await api(`/api/v1/usage/admin/orgs/${org.id}/limits`, { method: "PUT", body: { limits } });
      onSaved();
    });
  };

  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Limits of ${org.name}`}
      description="Monthly limits refuse new data once reached (ingest answers 429 until the month ends, UTC); the monitor limit refuses new monitors. Leave a field empty for no limit. Changes are audited."
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" type="submit" form="usage-limits" loading={act.busy}>
            Save limits
          </Button>
        </>
      }
    >
      <form id="usage-limits" onSubmit={submit} className="flex flex-col gap-5">
        {act.message && <Alert tone="danger">{act.message}</Alert>}
        {PRODUCTS.map((p) => (
          <fieldset key={p.id} className="flex flex-col gap-3">
            <legend className="mb-2 font-semibold">{p.label}</legend>
            <Field label={p.quota} error={act.field(`${p.id}.quota`)}>
              <NumberInput min={0} step={p.id === "observe" ? 0.1 : 1} value={numOrNull(draft[p.id].quota)} onValueChange={(v) => set(p.id, "quota", v)} />
            </Field>
            <Field label="Retention (days)" hint="Shorter than the instance's retention to take effect." error={act.field(`${p.id}.retentionDays`)}>
              <NumberInput min={1} max={3650} value={numOrNull(draft[p.id].retentionDays)} onValueChange={(v) => set(p.id, "retentionDays", v)} />
            </Field>
            {p.id === "errors" && (
              <Field
                label="Source map storage per project (MiB)"
                hint={`Uploads beyond it are refused. Empty: ${SOURCE_MAPS_DEFAULT_MIB.toLocaleString()} MiB.`}
                error={act.field(`${SOURCE_MAPS}.quota`)}
              >
                <NumberInput min={0} value={numOrNull(maps)} onValueChange={(v) => setMaps(numText(v))} />
              </Field>
            )}
          </fieldset>
        ))}
      </form>
    </Dialog>
  );
}
