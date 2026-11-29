// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { useNavigate } from "react-router";
import { Merge } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { useAction } from "@/kernel/data";
import { errorText, fmt, LoadError, shortId, useApi, useErrors } from "./lib";
import type { Issue } from "./types";

/** One grouping fingerprint of an issue (GET /issues/{issue}/fingerprints). */
export type Fingerprint = { id: string; primary: boolean; events: number; title: string; lastSeen: string | null };

/**
 * The fingerprints merged into an issue (GlitchTip's "Merged" tab), with Unmerge: the selected ones
 * and their events move into one new issue. Hidden while the issue has only its own fingerprint.
 */
export function MergedPanel({ issue }: { issue: Issue }) {
  const e = useErrors();
  const navigate = useNavigate();
  const id = shortId(issue.project, issue.number);
  const res = useApi<{ fingerprints: Fingerprint[]; unattributed: number }>(e.issueApi(id, "/fingerprints"));
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [confirm, setConfirm] = useState(false);
  const act = useAction();
  if (res.error) return <LoadError title="Could not load the merged fingerprints" error={res.error} retry={res.reload} />;
  const list = res.data?.fingerprints;
  if (!list || list.length < 2) return null;
  const aliases = list.filter((f) => !f.primary);
  const manage = e.canIn(issue.project, "errors.issues.manage");
  const toggle = (fp: string, on: boolean) =>
    setSelected((s) => {
      const next = new Set(s);
      if (on) next.add(fp);
      else next.delete(fp);
      return next;
    });
  const unmerge = () =>
    act.run(async () => {
      const r = await api<{ issue: Issue }>(e.issueApi(id, "/unmerge"), { method: "POST", body: { fingerprints: [...selected] } });
      setSelected(new Set());
      void navigate(e.href(`/issues/${shortId(r.issue.project, r.issue.number)}`));
    });
  const label = (f: Fingerprint) => (
    <span className="flex min-w-0 flex-col">
      <span className="break-words">{f.title || "No stored events"}</span>
      <span className="text-sm text-ink-2">
        {fmt(f.events)} {f.events === 1 ? "event" : "events"}
        {f.lastSeen && (
          <>
            , last <RelativeTime date={f.lastSeen} />
          </>
        )}
      </span>
    </span>
  );
  const unattributed = res.data?.unattributed ?? 0;

  return (
    <Panel icon={<Merge />} title="Merged" description="Fingerprints of the issues merged into this one. Unmerge moves the selected ones and their events into a new issue.">
      <div className="flex flex-col gap-4">
        <ul className="m-0 flex list-none flex-col gap-3 p-0">
          {list.map((f) => (
            <li key={f.id} className="flex min-w-0 flex-col gap-1">
              {f.primary || !manage ? (
                <div className="min-w-0">{label(f)}</div>
              ) : (
                <Checkbox label={label(f)} checked={selected.has(f.id)} disabled={!f.events} onCheckedChange={(c) => toggle(f.id, c === true)} />
              )}
              <span className="text-sm text-ink-2">
                <Copyable value={f.id} what="fingerprint" mono display={f.id.slice(0, 12)} />
                {f.primary && " (this issue's own, stays)"}
              </span>
            </li>
          ))}
        </ul>
        {unattributed > 0 && (
          <p className="m-0 text-sm text-ink-2">
            {fmt(unattributed)} {unattributed === 1 ? "event was" : "events were"} merged before fingerprints were recorded per event: they stay with this issue on
            unmerge.
          </p>
        )}
        {aliases.some((f) => !f.events) && manage && (
          <p className="m-0 text-sm text-ink-2">Fingerprints without stored events cannot be unmerged.</p>
        )}
        {act.error && <Alert tone="danger">{errorText(act.error, "fingerprints")}</Alert>}
        {manage && (
          <div className="flex flex-wrap items-center gap-3">
            <Button size="sm" onClick={() => setConfirm(true)} disabled={!selected.size} loading={act.busy}>
              Unmerge
            </Button>
            <span className="text-sm text-ink-2">
              {selected.size} of {aliases.length} selected
            </span>
          </div>
        )}
      </div>
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title={`Unmerge ${selected.size} ${selected.size === 1 ? "fingerprint" : "fingerprints"}?`}
        description={`The selected fingerprints and their stored events move into one new unresolved issue; new events with them arrive there. ${id} keeps its comments and status.`}
        confirmLabel="Unmerge"
        onConfirm={() => void unmerge()}
      />
    </Panel>
  );
}
