// SPDX-License-Identifier: AGPL-3.0-only

import { Link } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { Field } from "@a31labs/rax/field";
import { Switch } from "@a31labs/rax/switch";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { fmtDateTime } from "@/kernel/format";
import { ActionControl, categoryAction, type Sec, withCategoryAction } from "./lib";
import type { ReputationSource } from "./types";

// IP reputation (server reputation.go): tags of events from listed IPs, and the categories a project
// can block (datacenter is a tag only: the SDK sees IPs, not networks).

export const REPUTATION: Record<string, string> = {
  tor: "Tor exit node",
  botnet: "Botnet C2",
  spamhaus: "Spamhaus DROP",
  datacenter: "Data center",
};
export const REPUTATION_BLOCKABLE = ["tor", "botnet", "spamhaus"] as const;
const SOURCE: Record<string, string> = { tor: "Tor Project exit list", botnet: "abuse.ch Feodo Tracker", spamhaus: "Spamhaus DROP (IPv4 and IPv6)" };
// Credit where the list's terms require it (Spamhaus DROP: credit, its date and copyright text).
const CREDIT: Record<string, string> = { spamhaus: "The Spamhaus Project" };

export const reputationLabel = (t: string) => REPUTATION[t] ?? t;

/** Badges of an event's or IP's reputation tags; with `s` each links to the events carrying it. */
export function ReputationBadges({ s, tags }: { s?: Sec; tags: string[] | null | undefined }) {
  if (!tags?.length) return null;
  return (
    <span className="flex flex-wrap gap-1">
      {tags.map((t) => {
        const b = (
          <Badge key={t} tone={t === "datacenter" ? "info" : "warn"}>
            {reputationLabel(t)}
          </Badge>
        );
        return s ? (
          <Link key={t} to={s.href("/events", { reputation: t })} title={`Events tagged ${reputationLabel(t)}`}>
            {b}
          </Link>
        ) : (
          b
        );
      })}
    </span>
  );
}

/** Policy page settings: tagging on or off, each category's action, and the lists' state. */
export function ReputationField({
  edit,
  on,
  setOn,
  block,
  monitor,
  setLists,
  sources,
  error,
}: {
  edit: boolean;
  on: boolean;
  setOn: (v: boolean) => void;
  block: string[];
  monitor: string[];
  setLists: (block: string[], monitor: string[]) => void;
  sources: ReputationSource[];
  error?: string;
}) {
  const source = (cat: string) => {
    const list = sources.filter((x) => x.category === cat);
    if (!list.length) return on ? "Downloading within a few minutes after saving." : "";
    const failed = list.find((x) => x.error);
    const newest = list.map((x) => x.fetchedAt).filter((x): x is string => !!x).sort().at(-1);
    const copyright = [...new Set(list.map((x) => x.copyright).filter(Boolean))].join(", ");
    const listed = list.map((x) => x.listedAt).filter((x): x is string => !!x).sort();
    return (
      <>
        {`${SOURCE[cat]}: ${list.reduce((n, x) => n + x.entries, 0)} ranges`}
        {newest && (
          <>
            {", updated "}
            <RelativeTime date={newest} />
          </>
        )}
        {failed && <span className="text-danger-ink">{` (last download failed: ${failed.error})`}</span>}
        {CREDIT[cat] && (copyright || listed.length > 0) && (
          <span className="block">{[`Data: ${CREDIT[cat]}`, copyright, listed.length && `list of ${listed.map(fmtDateTime).join(" and ")}`].filter(Boolean).join(", ")}</span>
        )}
      </>
    );
  };
  return (
    <Field
      label="IP reputation"
      error={error}
      hint="Off by default. When on, Pulseward downloads public lists daily (Tor exit nodes, Spamhaus DROP, abuse.ch Feodo Tracker) and tags events from listed IPs and well-known data center networks. Per category: Block refuses guarded requests, Monitor only reports them."
    >
      <div className="flex flex-col gap-2">
        <Switch label="Tag events from listed IPs" checked={on} onCheckedChange={setOn} disabled={!edit} />
        {on &&
          REPUTATION_BLOCKABLE.map((c) => (
            <div key={c} className="flex flex-col gap-1">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>{reputationLabel(c)}</span>
                <ActionControl label={`${reputationLabel(c)} action`} value={categoryAction(c, block, monitor)} disabled={!edit} onChange={(a) => setLists(...withCategoryAction(c, a, block, monitor))} />
              </div>
              <span className="text-sm text-ink-2">{source(c)}</span>
            </div>
          ))}
      </div>
    </Field>
  );
}
