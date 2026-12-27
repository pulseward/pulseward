// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { Ban, Plus } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { useToast } from "@a31labs/rax/toast";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { useDebouncedParam } from "@/kernel/url-state";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { actionsMarkdown } from "./ai";
import { AccountLink, describeAction, fmt, fmtTime, IpLink, LoadMore, personName, short, useCursorList, useParam, useSecurity, type Sec } from "./lib";
import type { Action } from "./types";

type ActionType = Action["type"];
type Kind = Action["kind"];

const TYPES: { value: ActionType; label: string; hint?: string; kinds: Kind[] }[] = [
  { value: "block", label: "Block", hint: "A blocked account is also signed out.", kinds: ["ip", "cidr", "account"] },
  { value: "allow", label: "Allow", hint: "Exempt from the rules.", kinds: ["ip", "cidr", "account"] },
  { value: "step_up", label: "Require new sign-in", hint: "Signs out current sessions.", kinds: ["account"] },
  { value: "lock_suggested", label: "Suggest locking the account", hint: "Only recorded for your team.", kinds: ["account"] },
  { value: "clear", label: "Lift local blocks", hint: "The SDKs drop their rule blocks and counters.", kinds: ["ip", "account"] },
];
export const DURATIONS = [
  { value: "15", label: "15 minutes" },
  { value: "60", label: "1 hour" },
  { value: "1440", label: "1 day" },
  { value: "10080", label: "7 days" },
  { value: "never", label: "Until revoked" },
];
const KIND_LABEL: Record<Kind, string> = { ip: "IP address", cidr: "IP range (CIDR)", account: "Account (user ID, email or email hash)" };

export type ActionDraft = { type?: ActionType; kind?: Kind; value?: string; findingId?: string; reason?: string };

const ALL = "*"; // the project select's value for an org-wide action

/**
 * Creates a response action in one project, or org-wide for every project (blocks reach the SDKs
 * on their next policy poll, within a minute). `projects` lists the project slugs to choose from;
 * "All projects" is offered to users who may act org-wide.
 */
export function ActionDialog({ s, projects, draft, onClose, onDone }: { s: Sec; projects: string[]; draft: ActionDraft | null; onClose: () => void; onDone: (a: Action) => void }) {
  const toast = useToast();
  const [type, setType] = useState<ActionType>(draft?.type ?? "block");
  const [kind, setKind] = useState<Kind>(draft?.kind ?? "ip");
  const [value, setValue] = useState(draft?.value ?? "");
  const [minutes, setMinutes] = useState(draft?.type === "allow" ? "never" : "60");
  const [reason, setReason] = useState(draft?.reason ?? "");
  const orgWide = s.canAll("security.actions.manage");
  const [project, setProject] = useState(projects[0] ?? (orgWide ? ALL : ""));
  const act = useAction();
  const { busy, error: err } = act;
  const { kinds, hint } = TYPES.find((t) => t.value === type)!;
  const submit = () =>
    act.run(async () => {
    const res = await api<{ action: Action }>(project === ALL ? s.entityApi("/actions") : s.projectApi(project, "/actions"), {
      method: "POST",
      body: { type, kind, value, reason, findingId: draft?.findingId, minutes: type === "lock_suggested" || type === "clear" || minutes === "never" ? null : Number(minutes) },
    });
    toast.show({ title: `${describeAction(res.action)}: ${short(res.action.value)}`, description: "The SDKs pick it up within a minute.", tone: "ok" });
    onDone(res.action);
    });
  return (
    <Dialog
      open={draft !== null}
      onOpenChange={(o) => !o && onClose()}
      title="New response action"
      description="Actions are audited and can be revoked at any time. Blocks always apply, whatever the policy's actions; temporary is the default."
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" type="submit" form="security-action-form" loading={busy} disabled={!project || !value.trim()}>
            Save action
          </Button>
        </>
      }
    >
      <form
        id="security-action-form"
        className="flex flex-col gap-4"
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          if (project && value.trim() && !busy) void submit();
        }}
      >
        {act.message && <p className="m-0 text-sm text-danger-ink">{act.message}</p>}
        {(projects.length > 1 || orgWide) && (
          <Field label="Project" hint={project === ALL ? "Applies to every project of the organization, including projects created later." : undefined}>
            <Select
              value={project}
              onValueChange={setProject}
              items={[...(orgWide ? [{ value: ALL, label: "All projects" }] : []), ...projects.map((p) => ({ value: p, label: p }))]}
            />
          </Field>
        )}
        <Field label="Action" hint={hint} error={err?.fields.type}>
          <Select
            value={type}
            onValueChange={(v) => {
              setType(v);
              const k = TYPES.find((t) => t.value === v)!.kinds;
              if (!k.includes(kind)) setKind(k[0]!);
            }}
            items={TYPES.map((t) => ({ value: t.value, label: t.label }))}
          />
        </Field>
        <Field label="Applies to" error={err?.fields.kind}>
          <Select value={kind} onValueChange={setKind} items={kinds.map((k) => ({ value: k, label: KIND_LABEL[k] }))} />
        </Field>
        <Field label="Value" error={err?.fields.value} hint={kind === "account" ? "An email is hashed before it is stored." : undefined}>
          <Input mono value={value} onChange={(e) => setValue(e.target.value)} placeholder={kind === "ip" ? "203.0.113.7" : kind === "cidr" ? "203.0.113.0/24" : "user ID or email"} />
        </Field>
        {type === "clear" && <p className="m-0 text-sm text-ink-2">Every SDK instance lifts its local blocks of this subject once, on its next policy poll. A block on the platform's list stays: revoke it separately.</p>}
        {type !== "lock_suggested" && type !== "clear" && (
          <Field label="Duration" error={err?.fields.minutes}>
            <Select value={minutes} onValueChange={setMinutes} items={DURATIONS} />
          </Field>
        )}
        <Field label="Reason" error={err?.fields.reason}>
          <Input value={reason} onChange={(e) => setReason(e.target.value)} placeholder="Why, for the actions log" />
        </Field>
      </form>
    </Dialog>
  );
}

function actionState(a: Action): [tone: "info" | "idle" | "danger" | "ok", label: string] {
  if (a.type === "lock_suggested") return ["info", "Recorded"];
  if (a.type === "clear") return a.active ? ["info", "Sent to SDKs"] : ["idle", "Done"];
  if (a.revokedAt) return ["idle", "Revoked"];
  return a.active ? [a.type === "block" ? "danger" : "ok", "Active"] : ["idle", "Expired"];
}

const expiresText = (a: Action) => (a.type === "lock_suggested" || a.type === "clear" ? "–" : a.expiresAt ? fmtTime(a.expiresAt) : "Never");

export function actionStatus(a: Action) {
  const [tone, label] = actionState(a);
  return <Badge tone={tone}>{label}</Badge>;
}

/** Revokes an active action after a confirmation. */
export function RevokeButton({ s, a, onDone }: { s: Sec; a: Action; onDone: () => void }) {
  const [open, setOpen] = useState(false);
  const toast = useToast();
  const allowed = a.orgWide ? s.canAll("security.actions.manage") : s.canIn(a.project, "security.actions.manage");
  if (!a.active || a.type === "lock_suggested" || a.type === "clear" || !allowed) return null;
  return (
    <>
      <Button size="sm" onClick={() => setOpen(true)}>
        Revoke
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={`Revoke "${describeAction(a)} ${a.value}"?`}
        description="The SDKs drop it on their next policy poll, within a minute."
        confirmLabel="Revoke"
        onConfirm={async () => {
          try {
            await api(a.orgWide ? s.entityApi(`/actions/${a.id}/revoke`) : s.projectApi(a.project, `/actions/${a.id}/revoke`), { method: "POST" });
            onDone();
          } catch (e) {
            toast.show({ title: "Could not revoke", description: (e as Error).message, tone: "danger" });
          }
        }}
      />
    </>
  );
}

function valueCell(s: Sec, a: Action) {
  return a.kind === "ip" ? <IpLink s={s} ip={a.value} hash="" /> : a.kind === "account" ? <AccountLink s={s} account={a.value} /> : <Copyable value={a.value} what="range" mono />;
}

export function actionColumns(s: Sec, reload: () => void): Column<Action>[] {
  return [
    {
      id: "action",
      header: "Action",
      wrap: true,
      cell: (a) => (
        <span className="flex min-w-0 flex-col">
          <span>{describeAction(a)}</span>
          <span className="text-sm text-ink-2">
            {a.orgWide ? "All projects" : a.project}
            {a.automatic && " · automatic"}
            {a.findingId && (
              <>
                {" · "}
                <Link className="text-accent-text hover:underline" to={s.href(`/findings/${a.findingId}`)} aria-label={`Open finding ${a.findingId}`}>
                  finding
                </Link>
              </>
            )}
          </span>
          <span className="whitespace-nowrap sm:hidden">{valueCell(s, a)}</span>
        </span>
      ),
      sortValue: describeAction,
    },
    {
      id: "value",
      hideBelow: "sm", // shown in the Action cell on phones
      sortValue: (a) => a.value,
      hideable: true,
      header: "Value",
      cell: (a) => valueCell(s, a),
    },
    {
      id: "status",
      header: "Status",
      wrap: true,
      // Expiry and reason have their own columns from md/lg; below that they would be unreachable (no detail view).
      cell: (a) => (
        <span className="flex flex-col gap-1">
          {actionStatus(a)}
          {/* Blocks: the requests the SDKs refused for it since it was created (SDK 0.6.0+). */}
          {a.refused !== undefined && (
            <span className="text-sm text-ink-2" title="Requests the app's SDK refused for this block (reported by SDK 0.6.0 or later)">
              {fmt(a.refused)} refused
            </span>
          )}
          <span className="text-sm text-ink-2 md:hidden">Expires {expiresText(a)}</span>
          {a.reason && (
            <span className="line-clamp-3 text-sm text-ink-2 lg:hidden" title={a.reason}>
              {a.reason}
            </span>
          )}
        </span>
      ),
      sortValue: (a) => actionState(a)[1],
      hideable: true,
    },
    {
      id: "expires",
      hideBelow: "md",
      header: "Expires",
      cell: expiresText,
      // "Never" sorts after every date; recorded-only actions have no expiry
      sortValue: (a) => (a.type === "lock_suggested" || a.type === "clear" ? null : (a.expiresAt ?? "9999")),
      firstSort: "desc",
      hideable: true,
    },
    {
      id: "by",
      hideBelow: "md",
      sortValue: (a) => a.createdAt,
      firstSort: "desc",
      hideable: true,
      header: "By",
      cell: (a) => (
        <span className="flex flex-col">
          <span>{a.automatic ? "Pulseward" : `${a.byAgent ? "Agent of " : ""}${personName(a.createdBy)}`}</span>
          <span className="text-sm text-ink-2">
            <RelativeTime date={a.createdAt} />
          </span>
        </span>
      ),
    },
    { id: "reason", hideBelow: "lg", wrap: true, header: "Reason", cell: (a) => <span className="line-clamp-2 max-w-48" title={a.reason || undefined}>{a.reason || "–"}</span>, sortValue: (a) => a.reason || null, hideable: true },
    { id: "revoke", header: "Revoke", actions: true, cell: (a) => <RevokeButton s={s} a={a} onDone={reload} /> },
  ];
}

/** Actions log: every block, allow, new sign-in and lock suggestion, manual and automatic. */
export function ActionsPage() {
  const s = useSecurity();
  const navigate = useNavigate();
  const { params, set } = useParam();
  const active = params.get("active") === "true";
  const blocks = active && params.get("type") === "block"; // the overview's "Active blocks"
  const [query, setQuery, applied] = useDebouncedParam("q");
  // The server searches (q: an IP, also within blocked ranges, an account or text), so older actions are found too.
  const list = useCursorList<Action>(s.api("/actions", { active: active ? "true" : null, type: blocks ? "block" : null, q: applied.trim() || null }), "actions");
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  const actIn = s.projectsWith("security.actions.manage");
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Ban />}
        title="Actions"
        actions={
          <div className="flex flex-wrap gap-2">
            <CopyForAI getText={() => actionsMarkdown(list.rows, s.scopeName)} />
            {(actIn.length > 0 || s.canAll("security.actions.manage")) && (
              <Button variant="primary" onClick={() => setDraft({})}>
                <Plus aria-hidden /> New action
              </Button>
            )}
          </div>
        }
      />
      <FilterBar query={query} onQueryChange={setQuery} placeholder="IP, account, or text in value or reason" active={active || blocks ? 1 : 0}>
        <SegmentedControl
          label="Show"
          value={blocks ? "blocks" : active ? "active" : "all"}
          onValueChange={(v) => set({ active: v === "all" ? null : "true", type: v === "blocks" ? "block" : null })}
          items={[
            { value: "all", label: "All actions" },
            { value: "active", label: "Active" },
            { value: "blocks", label: "Active blocks" },
          ]}
        />
      </FilterBar>
      <DataTable
        label="Actions"
        title="Actions log"
        rows={list.rows}
        columns={actionColumns(s, list.reload)}
        getRowId={(a) => a.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={1000}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No actions", description: "Blocks and other responses appear here, with who took them and when." }}
      />
      <LoadMore list={list} />
      {draft && (
        <ActionDialog
          s={s}
          projects={actIn}
          draft={draft}
          onClose={() => setDraft(null)}
          onDone={() => {
            setDraft(null);
            list.reload();
          }}
        />
      )}
    </div>
  );
}
