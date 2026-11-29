// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Dialog } from "@a31labs/rax/dialog";
import { FieldGroup } from "@a31labs/rax/field";
import { api } from "@/kernel/api";
import { ChannelPicker, useChannels } from "@/kernel/channels";
import { useAction } from "@/kernel/data";

export type ChannelAction = "add_channels" | "remove_channels";

/**
 * Adds channels to, or removes them from, the selected monitors' own channels (`POST /monitors/bulk`).
 * Adding switches monitors on default channels to "default + these"; monitors with notifications off
 * are skipped. Removing leaves the default channels alone (they belong to the alert rule).
 */
export function BulkChannelsDialog({ action, ids, apiBase, onClose, onDone }: { action: ChannelAction; ids: string[]; apiBase: string; onClose: () => void; onDone: () => void }) {
  const channels = useChannels();
  const [picked, setPicked] = useState<string[]>([]);
  const [result, setResult] = useState<{ affected: number; skipped: number } | null>(null);
  const act = useAction();
  const adding = action === "add_channels";
  const submit = () =>
    act.run(async () => {
      setResult(await api<{ affected: number; skipped: number }>(`${apiBase}/monitors/bulk`, { method: "POST", body: { ids, action, channelIds: picked } }));
      onDone();
    });
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`${adding ? "Add channels to" : "Remove channels from"} ${ids.length} monitors`}
      footer={
        result ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button variant="primary" onClick={() => void submit()} loading={act.busy} disabled={picked.length === 0}>
              {adding ? "Add channels" : "Remove channels"}
            </Button>
          </>
        )
      }
    >
      {result ? (
        <Alert tone={result.affected > 0 ? "ok" : "info"}>
          {result.affected} monitors changed.
          {result.skipped > 0 &&
            (adding
              ? ` ${result.skipped} skipped: their notifications are off, or they would exceed 20 channels.`
              : ` ${result.skipped} skipped: they had none of these as their own channels.`)}
        </Alert>
      ) : (
        <div className="flex flex-col gap-4">
          <p className="m-0 text-sm text-ink-2">
            {adding
              ? "Monitors on the default channels keep them and get these in addition; monitors with notifications off are skipped."
              : "Removes these from the monitors' own channels. Default channels come from the alert rule (Uptime > Alerts) and stay."}
          </p>
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          <FieldGroup label="Channels" error={act.field("channelIds")}>
            <ChannelPicker channels={channels} value={picked} onChange={setPicked} />
          </FieldGroup>
        </div>
      )}
    </Dialog>
  );
}
