// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { FileDrop } from "@a31labs/rax/file-drop";
import { Textarea } from "@a31labs/rax/textarea";
import { api, ApiError } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { ProjectField, textLink, useDefaultProject, useUptime } from "./lib";

type Note = { name: string; reason: string };
/** skipped: monitors not created; notes: imported only in part (and Kuma notifications not imported); channels: notification channels created. */
type Imported = { id?: string; name: string; type: string; paused: boolean; pushPath?: string; pushUrl?: string };
type Result = { created: number; monitors?: Imported[]; skipped: Note[]; notes?: Note[]; channels?: number };

/** `.env` lines with the push URL of each imported heartbeat, named after the monitor. */
export function pushEnv(list: Imported[], origin: string) {
  return list
    .filter((m) => m.pushPath)
    .map((m) => `PULSEWARD_HEARTBEAT_${m.name.toUpperCase().replace(/[^A-Z0-9]+/g, "_").replace(/^_+|_+$/g, "") || "URL"}=${m.pushUrl ?? origin + m.pushPath}`)
    .join("\n");
}

function NoteList({ items }: { items: Note[] }) {
  return (
    <ul className="m-0 flex max-h-64 flex-col gap-1 overflow-auto pl-5 text-sm">
      {items.map((s, i) => (
        <li key={i}>
          <span className="font-semibold">{s.name}</span>: {s.reason}
        </li>
      ))}
    </ul>
  );
}

/** Imports a Pulseward export or an Uptime Kuma backup (Settings > Backup > Export in Kuma 1.x). */
export function ImportDialog({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const u = useUptime();
  const [project, setProject] = useState(useDefaultProject("uptime.monitors.manage"));
  const [text, setText] = useState("");
  const act = useAction();
  const { busy } = act;
  const [result, setResult] = useState<Result | null>(null);
  const f = act.fields;
  const run = async () => {
    await act.run(async () => {
        let data: unknown;
        try {
          data = JSON.parse(text);
        } catch {
          throw new ApiError(422, "invalid", "Not JSON", { data: "is not valid JSON" });
        }
        const r = await api<Result>(`${u.apiBase}/monitors/import`, { method: "POST", body: { project, data } });
        setResult(r);
        onDone();
    });
  };
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="Import monitors"
      description="A Pulseward export or an Uptime Kuma 1.x backup JSON (its webhook, Slack, Discord, Teams and Google Chat notifications become notification channels). Secrets are not part of exports: monitors that need one are created paused, enter it on their page."
      footer={
        result ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <Button variant="primary" onClick={() => void run()} loading={busy} disabled={!text.trim()}>
            Import
          </Button>
        )
      }
    >
      {result ? (
        <div className="flex flex-col gap-3">
          <Alert tone={result.skipped.length ? "warn" : "ok"} title={`${result.created} monitors imported`}>
            {result.skipped.length ? `${result.skipped.length} skipped:` : "Nothing was skipped."}
            {!!result.channels && ` ${result.channels} notification channels created from Uptime Kuma notifications.`}
          </Alert>
          {result.skipped.length > 0 && <NoteList items={result.skipped} />}
          {!!result.monitors?.length && (
            <ul className="m-0 flex max-h-48 flex-col gap-1 overflow-auto pl-5 text-sm">
              {result.monitors.map((m, i) => (
                <li key={m.id ?? i}>
                  {m.id ? (
                    <Link to={u.href(`/monitors/${m.id}`)} className={textLink}>
                      {m.name}
                    </Link>
                  ) : (
                    m.name
                  )}
                  {m.paused && " (paused)"}
                </li>
              ))}
            </ul>
          )}
          {pushEnv(result.monitors ?? [], window.location.origin) && (
            <CodeBlock title="Heartbeat push URLs (.env)" code={pushEnv(result.monitors ?? [], window.location.origin)} />
          )}
          {!!result.notes?.length && (
            <>
              <h3 className="m-0 text-base font-semibold">Imported in part</h3>
              <NoteList items={result.notes} />
            </>
          )}
        </div>
      ) : (
        <div className="flex flex-col gap-4">
          <ProjectField value={project} onChange={setProject} permission="uptime.monitors.manage" error={f.project} />
          <FileDrop accept=".json,application/json" maxSize={5 << 20} label="Choose a JSON file" hint="or drop it here (at most 5 MB)" onFiles={(files) => void files[0]?.text().then(setText)} />
          <Field label="JSON" error={f.data}>
            <Textarea value={text} onChange={(e) => setText(e.target.value)} rows={6} className="font-mono" placeholder='{"format": "pulseward-uptime", ...} or an Uptime Kuma backup' />
          </Field>
          {act.message && <Alert tone="danger">{act.message}</Alert>}
        </div>
      )}
    </Dialog>
  );
}
