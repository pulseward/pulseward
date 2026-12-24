// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { textLink } from "@/kernel/entity-link";
import { useParam } from "@/kernel/url-state";
import { Link } from "react-router";
import { KeyRound, Plus, RefreshCw, Send, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Combobox } from "@a31labs/rax/combobox";
import { Drawer } from "@a31labs/rax/drawer";
import { CopyForAI, md } from "@/kernel/copy-for-ai";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { NumberInput } from "@a31labs/rax/number-input";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { TagInput } from "@a31labs/rax/tag-input";
import { Textarea } from "@a31labs/rax/textarea";
import { useToast } from "@a31labs/rax/toast";
import { useUnsaved } from "@/kernel/unsaved";
import { api, orgPath } from "@/kernel/api";
import { useSession, useTenant } from "@/kernel/context";
import { modules } from "@/modules";
import { visibleModules } from "@/core/shell/routing";
import type { Channel as ChannelItem } from "@/kernel/channels";
import { ErrorAlert, useAction, useApi, type Member } from "./lib";
import { AgentSetup, isAgent, type AgentType } from "./agent-setup";
import { SilenceNotice, Silences, type Silence } from "./silences";

// Mirrors apps/server/core/notify/api.go.
export type ChannelType = "slack" | "discord" | "teams" | "googlechat" | "webhook" | "alphorn" | "email" | "pagerduty" | "ntfy" | "telegram" | "push" | AgentType;
export type Channel = ChannelItem & {
  type: ChannelType;
  // Only in /channels/details (notify.channels.manage). URLs and secrets are write-only: the API
  // returns the host and whether a secret is set.
  host?: string;
  hasSecret?: boolean;
  /** Email channels: the recipient addresses (personal data, managers only). */
  recipients?: string[];
  /** Push channels: the user IDs of the members who get it (managers only). */
  members?: string[];
  /** Telegram channels: the chat ID (managers only). */
  chatId?: string;
  /** Telegram channels: the forum topic messages go to (managers only). */
  topicId?: number;
  /** PagerDuty channels: the account's service region. */
  region?: "us" | "eu";
  /** Generic webhook: the names of its own request headers (managers only; values are write-only). */
  headers?: string[];
  createdBy?: string | null;
  createdAt?: string;
  updatedAt?: string;
  /** Deliveries of the last 7 days. */
  stats?: { sent: number; failed: number; pending: number };
};
export type Delivery = {
  id: string;
  channelId: string;
  channelName: string;
  channelType: ChannelType;
  source: string;
  event: string;
  severity: string;
  title: string;
  url: string;
  status: "pending" | "sent" | "failed" | "silenced";
  attempts: number;
  lastError: string;
  createdAt: string;
  sentAt: string | null;
  nextAttemptAt: string;
  /** status silenced: the silence that held it back (name null once deleted). */
  silenceId?: string | null;
  silenceName?: string | null;
};

export const VIEW = "notify.channels.view";
export const MANAGE = "notify.channels.manage";

/** Generic webhook first (the default), then the rest by label. */
export const CHANNEL_TYPES: { value: ChannelType; label: string; placeholder: string }[] = [
  { value: "webhook", label: "Generic webhook", placeholder: "https://example.com/hooks/pulseward" },
  { value: "alphorn", label: "Alphorn", placeholder: "https://alphorn.example.com/n/…" },
  { value: "claude", label: "Claude Code", placeholder: "https://api.anthropic.com/v1/claude_code/routines/trig_…/fire" },
  { value: "discord", label: "Discord", placeholder: "https://discord.com/api/webhooks/…" },
  { value: "email", label: "Email", placeholder: "" },
  { value: "github", label: "GitHub Actions (Codex, Gemini)", placeholder: "https://github.com/acme/web" },
  { value: "googlechat", label: "Google Chat", placeholder: "https://chat.googleapis.com/v1/spaces/…" },
  { value: "grok", label: "Grok Build", placeholder: "https://api2.cursor.sh/automations/webhook/…" },
  { value: "teams", label: "Microsoft Teams", placeholder: "https://….logic.azure.com/workflows/…" },
  { value: "ntfy", label: "ntfy", placeholder: "https://ntfy.sh/pulseward-alerts-x7f3" },
  { value: "pagerduty", label: "PagerDuty", placeholder: "" },
  { value: "push", label: "Push", placeholder: "" },
  { value: "slack", label: "Slack", placeholder: "https://hooks.slack.com/services/…" },
  { value: "telegram", label: "Telegram", placeholder: "" },
];

/** Types posting to the vendor's own API: no URL, a required key (apps/server/core/notify/vendors.go). */
const VENDOR: ChannelType[] = ["pagerduty", "telegram"];
const REGIONS = [
  { value: "us", label: "US (default)" },
  { value: "eu", label: "EU" },
];

/** The secret field per type: label, hint and placeholder (Email and the chat webhooks have none). */
const SECRET: Partial<Record<ChannelType, { label: string; hint: string; placeholder: string }>> = {
  webhook: {
    label: "Signing secret",
    hint: 'Optional. Requests then carry X-Pulseward-Signature: t=<unix time>,v1=<hex HMAC-SHA256 of "<t>.<raw body>">. Verify it and reject old timestamps.',
    placeholder: "whsec_…",
  },
  alphorn: { label: "API key", hint: "Optional. Sent as Authorization: Bearer <key>, for Alphorn webhooks that require authentication.", placeholder: "Alphorn API key" },
  pagerduty: {
    label: "Integration key",
    hint: "The 32-character integration key of an Events API v2 integration on the PagerDuty service. Resolved notifications resolve the incident.",
    placeholder: "Integration key",
  },
  telegram: { label: "Bot token", hint: "From @BotFather. Add the bot to the chat (or channel, as an admin) first.", placeholder: "123456789:AAH…" },
  ntfy: { label: "Access token", hint: "Optional. For protected topics: an access token with write access (sent as Authorization: Bearer).", placeholder: "tk_…" },
  claude: { label: "Token", hint: "The token of the task's API trigger (Generate token). Claude shows it once; it starts this task only.", placeholder: "sk-ant-oat01-…" },
  grok: { label: "Auth header", hint: "From Generate auth header on the automation's webhook trigger. The whole header line works too.", placeholder: "Authorization: Bearer …" },
  github: { label: "GitHub token", hint: "A fine-grained token for this repository with Contents: read and write.", placeholder: "github_pat_…" },
};
/** The URL field of types with a URL of their own kind; the others say "Webhook URL". */
const URL_LABEL: Partial<Record<ChannelType, string>> = { alphorn: "Alphorn webhook URL", ntfy: "Topic URL", claude: "Fire URL", github: "Repository" };
/** A saved URL carries over to another type only within its kind (server: urlKind). */
const urlKind = (t: ChannelType) => (t === "ntfy" || isAgent(t) ? t : "");

/** "Name: value" lines as the API takes them; null when a line is no header. */
export function parseHeaders(text: string): Record<string, string> | null {
  const out: Record<string, string> = {};
  for (const line of text.split("\n")) {
    if (!line.trim()) continue;
    const i = line.indexOf(":");
    const name = line.slice(0, i).trim();
    if (i < 1 || !line.slice(i + 1).trim() || name in out) return null;
    out[name] = line.slice(i + 1).trim();
  }
  return out;
}

export const channelTypeLabel = (t: ChannelType) => CHANNEL_TYPES.find((x) => x.value === t)?.label ?? t;

const MAX_RECIPIENTS = 20;
const looksLikeEmail = (v: string) => (/^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/.test(v) ? undefined : "Enter an email address");

/** Where a channel points, for the list: the webhook host or the number of recipients. */
function destination(c: Channel) {
  if (c.type === "email") return c.recipients ? `${c.recipients.length} ${c.recipients.length === 1 ? "recipient" : "recipients"}` : "";
  if (c.type === "push") return c.members ? `${c.members.length} ${c.members.length === 1 ? "member" : "members"}` : "";
  return c.host ?? "";
}


function DeliveryStatus({ d }: { d: Delivery }) {
  if (d.status === "sent") return <Badge tone="ok">Sent</Badge>;
  if (d.status === "failed") return <Badge tone="danger">Failed</Badge>;
  if (d.status === "silenced") return <Badge tone="idle">Silenced</Badge>;
  return <Badge tone="warn">{d.attempts > 0 ? "Retrying" : "Pending"}</Badge>;
}

/** Link to the delivery log filtered by channel and status (keeps other params). */
function logHref(channel: string, status?: string) {
  const q = new URLSearchParams({ channel, ...(status && { status }) });
  return `?${q}#deliveries`;
}

/**
 * Organization settings > Notifications: the org's channels (?edit=<id|new> opens the drawer) and
 * the delivery log (?channel=&status= filter it). Members see the channel list read-only.
 */
/** "Copy for AI" of the delivery log: what was sent where, and why deliveries failed (no URLs or secrets). */
function deliveriesText(list: Delivery[], filters: { channel: string; status: string }) {
  return md.join(
    md.heading(1, "Pulseward notification deliveries"),
    "Alert notifications of Pulseward (errors, observe, security, uptime) sent to our notification channels, newest first, last 7 days. Retries: 5 attempts with backoff; 401/403/404/410 are permanent failures. Silenced = held back by a silence, never sent.",
    md.kv([["Filter channel", filters.channel], ["Filter status", filters.status], ["Deliveries shown", list.length]]),
    list.length
      ? md.table(["Created", "Status", "Attempts", "Channel", "Type", "Source", "Event", "Severity", "Title", "Last error"], list.map((d) => [d.createdAt, d.status, d.attempts, d.channelName, d.channelType, d.source, d.event, d.severity, d.title, d.lastError]))
      : "None.",
    "Please explain failing deliveries (likely cause per channel and how to fix it) and whether the alert volume looks healthy.",
  );
}

export function NotificationsPage() {
  const { org, can } = useTenant();
  const { params, set } = useParam();
  const canManage = can(MANAGE);
  const base = `${orgPath(org.slug)}/notify`;
  // Members get names and types only; managers the details (host, secret set, delivery counts).
  const channels = useApi<{ channels: Channel[]; mailEnabled?: boolean }>(`${base}/channels${canManage ? "/details" : ""}`);
  const fChannel = params.get("channel") ?? "";
  const fStatus = params.get("status") ?? "";
  const q = new URLSearchParams({ ...(fChannel && { channel: fChannel }), ...(fStatus && { status: fStatus }) }).toString();
  const deliveries = useApi<{ deliveries: Delivery[] }>(canManage ? `${base}/deliveries${q ? `?${q}` : ""}` : null);
  const silences = useApi<{ silences: Silence[] }>(`${base}/silences`);
  const edit = params.get("edit");
  const editing = edit === "new" ? null : channels.data?.channels.find((c) => c.id === edit);
  const setParam = (k: string, v: string | null) => set({ [k]: v });

  const allColumns: Column<Channel>[] = [
    {
      id: "name",
      header: "Channel",
      sortValue: (c) => c.name,
      cell: (c) => (
        <span className="flex max-w-64 min-w-0 flex-col sm:max-w-md">
          <span className="truncate" title={c.name}>
            {c.name}
          </span>
          <span className="truncate text-sm font-normal text-ink-2" title={destination(c) || undefined}>
            {channelTypeLabel(c.type)}
            {destination(c) && ` · ${destination(c)}`}
          </span>
        </span>
      ),
    },
    {
      id: "status",
      header: "Status",
      cell: (c) => (c.enabled ? <Badge tone="ok">Enabled</Badge> : <Badge tone="idle">Disabled</Badge>),
      sortValue: (c) => (c.enabled ? "Enabled" : "Disabled"),
      hideable: true,
    },
    {
      id: "deliveries",
      header: "Last 7 days",
      // failures first when sorted descending, then volume
      sortValue: (c) => (c.stats ? c.stats.failed * 1e6 + c.stats.sent + c.stats.pending : 0),
      firstSort: "desc",
      hideable: true,
      cell: (c) => {
        const st = c.stats ?? { sent: 0, failed: 0, pending: 0 };
        const parts: [number, string, string][] = [
          [st.sent, "sent", "sent"],
          [st.failed, "failed", "failed"],
          [st.pending, "pending", "pending"],
        ];
        const shown = parts.filter(([n]) => n > 0);
        if (shown.length === 0) return <span className="text-ink-2">No deliveries</span>;
        return (
          <span className="flex flex-wrap gap-x-3" onClick={(ev) => ev.stopPropagation()}>
            {shown.map(([n, label, status]) =>
              canManage ? (
                <Link key={status} to={logHref(c.id, status)} className={status === "failed" ? "font-semibold text-danger-ink underline underline-offset-2" : textLink}>
                  {n} {label}
                </Link>
              ) : (
                <span key={status}>
                  {n} {label}
                </span>
              ),
            )}
          </span>
        );
      },
    },
  ];

  const channelColumns = canManage ? allColumns : allColumns.filter((c) => c.id !== "deliveries");

  const deliveryColumns: Column<Delivery>[] = [
    {
      id: "status",
      header: "Status",
      sortValue: (d) => d.status,
      wrap: true, // the error is read in full on touch screens too, no hover title
      cell: (d) => (
        <span className="flex flex-col items-start gap-1">
          <DeliveryStatus d={d} />
          {d.status === "silenced" && d.silenceName !== undefined && (
            <span className="max-w-56 text-sm [overflow-wrap:anywhere] text-ink-2">by {d.silenceName ? `“${d.silenceName}”` : "a silence"}</span>
          )}
          {d.lastError && (
            <span className="max-w-56 text-sm [overflow-wrap:anywhere] text-ink-2">
              {d.lastError}
            </span>
          )}
        </span>
      ),
    },
    {
      id: "notification",
      header: "Notification",
      sortValue: (d) => d.title,
      hideable: true,
      cell: (d) => (
        <span className="flex max-w-72 min-w-0 flex-col sm:max-w-lg">
          {d.url ? (
            <a href={d.url} className={`truncate ${textLink}`} title={d.title}>
              {d.title}
            </a>
          ) : (
            <span className="truncate" title={d.title}>
              {d.title}
            </span>
          )}
          <span className="truncate font-mono text-sm text-ink-2" title={`${d.source} · ${d.event}`}>
            {d.source} · {d.event}
          </span>
        </span>
      ),
    },
    {
      id: "channel",
      header: "Channel",
      sortValue: (d) => d.channelName,
      hideable: true,
      cell: (d) => (
        <Link to={logHref(d.channelId)} className={`block max-w-48 truncate ${textLink}`} title={`${d.channelName} (${channelTypeLabel(d.channelType)})`}>
          {d.channelName}
        </Link>
      ),
    },
    { id: "attempts", header: "Attempts", numeric: true, cell: (d) => d.attempts, sortValue: (d) => d.attempts, firstSort: "desc", hideable: true },
    { id: "time", header: "Created", cell: (d) => <RelativeTime date={d.createdAt} />, sortValue: (d) => d.createdAt, firstSort: "desc", hideable: true },
  ];

  const channelItems = [{ value: "", label: "All channels" }, ...(channels.data?.channels ?? []).map((c) => ({ value: c.id, label: c.name }))];

  return (
    <div className="flex flex-col gap-6">
      <SilenceNotice silences={silences.data?.silences ?? []} />
      <DataTable
        title="Notification channels"
        description="Where alerts of every product go: Slack, Discord, Microsoft Teams, Google Chat, a Generic webhook, Alphorn, Email, PagerDuty, ntfy, Telegram, as push notifications to members, or to a coding agent that works on the problem (Claude Code, Grok Build, GitHub Actions). Alert rules pick channels by name."
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setParam("edit", "new")}>
              <Plus aria-hidden /> New channel
            </Button>
          )
        }
        label="Notification channels"
        rows={channels.data?.channels ?? []}
        columns={channelColumns}
        getRowId={(c) => c.id}
        state={channels.state}
        error={channels.error?.message}
        onRetry={channels.reload}
        pageSize={1000}
        rowHref={canManage ? (c) => `?edit=${c.id}` : undefined}
        onRowNavigate={(h) => setParam("edit", new URLSearchParams(h.slice(1)).get("edit"))}
        empty={{
          title: "No notification channels",
          description: canManage ? "Add a channel, then pick it in an alert rule." : "Ask an admin to add a channel.",
          action: canManage && (
            <Button variant="primary" onClick={() => setParam("edit", "new")}>
              New channel
            </Button>
          ),
        }}
      />
      <Silences base={base} silences={silences.data?.silences ?? []} state={silences.state} error={silences.error?.message} reload={silences.reload} />
      {canManage && (
        <div id="deliveries">
          <DataTable
            title="Delivery log"
            description="The newest 100 notifications of the last 7 days. Failed deliveries are retried up to 5 times (after 30 s, 2, 8 and 32 min)."
            actions={
              <div className="flex flex-wrap gap-2">
                <CopyForAI size="sm" getText={() => deliveriesText(deliveries.data?.deliveries ?? [], { channel: fChannel, status: fStatus })} />
                <Button size="sm" onClick={deliveries.reload}>
                  <RefreshCw aria-hidden /> Refresh
                </Button>
              </div>
            }
            toolbar={
              <div className="flex flex-wrap items-center gap-3">
                <Select aria-label="Channel" className="w-full sm:w-56" value={fChannel} onValueChange={(v) => setParam("channel", v || null)} items={channelItems} />
                <Select
                  aria-label="Status"
                  className="w-full sm:w-40"
                  value={fStatus}
                  onValueChange={(v) => setParam("status", v || null)}
                  items={[
                    { value: "", label: "All statuses" },
                    { value: "sent", label: "Sent" },
                    { value: "failed", label: "Failed" },
                    { value: "pending", label: "Pending" },
                    { value: "silenced", label: "Silenced" },
                  ]}
                />
              </div>
            }
            label="Delivery log"
            rows={deliveries.data?.deliveries ?? []}
            columns={deliveryColumns}
            getRowId={(d) => d.id}
            state={deliveries.state}
            error={deliveries.error?.message}
            onRetry={deliveries.reload}
            pageSize={25}
            empty={{ title: "No deliveries", description: fChannel || fStatus ? "Nothing matches the filter." : "Notifications and tests show up here." }}
          />
        </div>
      )}
      {canManage && (edit === "new" || editing) && (
        <ChannelDrawer
          key={edit}
          base={base}
          channel={editing ?? null}
          mailEnabled={channels.data?.mailEnabled ?? false}
          onClose={() => setParam("edit", null)}
          onSaved={(id) => {
            channels.reload();
            // A new push channel stays open for "Send test": its members may have no device with push yet.
            setParam("edit", id);
          }}
          onDeleted={() => {
            channels.reload();
            deliveries.reload();
            setParam("edit", null);
          }}
          onTested={() => {
            channels.reload();
            deliveries.reload();
          }}
        />
      )}
    </div>
  );
}

/** 32 random bytes, hex: a signing secret for the Generic webhook. */
function newSecret() {
  const b = new Uint8Array(32);
  crypto.getRandomValues(b);
  return "whsec_" + Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

function ChannelDrawer({
  base,
  channel,
  mailEnabled,
  onClose,
  onSaved,
  onDeleted,
  onTested,
}: {
  base: string;
  channel: Channel | null;
  mailEnabled: boolean;
  onClose: () => void;
  onSaved: (testNext: string | null) => void;
  onDeleted: () => void;
  onTested: () => void;
}) {
  const [name, setName] = useState(channel?.name ?? "");
  const [type, setType] = useState<ChannelType>(channel?.type ?? "webhook");
  const [enabled, setEnabled] = useState(channel?.enabled ?? true);
  const [url, setUrl] = useState("");
  const [recipients, setRecipients] = useState<string[]>(channel?.recipients ?? []);
  const [members, setMembers] = useState<string[]>(channel?.members ?? []);
  const [chatId, setChatId] = useState(channel?.chatId ?? "");
  const [topicId, setTopicId] = useState<number | null>(channel?.topicId ?? null);
  const [region, setRegion] = useState<string>(channel?.region ?? "us");
  // undefined = keep the stored secret, "" = remove it.
  const [secret, setSecret] = useState<string | undefined>(undefined);
  // Same for the Generic webhook's own headers, one "Name: value" per line.
  const [headers, setHeaders] = useState<string | undefined>(undefined);
  const [headersError, setHeadersError] = useState<string>();
  const dirty = useUnsaved({ name, type, enabled, url, recipients, members, chatId, topicId, region, secret, headers });
  const [test, setTest] = useState<{ ok: boolean; error?: string } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const save = useAction();
  const tester = useAction();
  const { user } = useSession();
  const { org, can, moduleEnabled } = useTenant();
  // New channels only: products that can put the channel to use at once (e.g. Uptime's default alerts).
  const uses = channel ? [] : visibleModules(modules, can, moduleEnabled).filter((m) => m.channelDefaults && can(m.channelDefaults.permission));
  const [applyTo, setApplyTo] = useState<string[]>([]);
  const toast = useToast();
  const meta = CHANNEL_TYPES.find((t) => t.value === type)!;
  const secretMeta = SECRET[type];
  const usesSecret = !!secretMeta;
  const email = type === "email";
  const push = type === "push";
  const vendor = VENDOR.includes(type);
  const orgMembers = useApi<{ members: Member[] }>(push && can("tenancy.members.view") ? `${orgPath(org.slug)}/members` : null);
  const memberItems = (orgMembers.data?.members ?? []).map((m) => ({ value: m.userId, label: m.name || m.email, keywords: [m.email] }));
  // Someone who left stays selected until removed here; the server sends them nothing.
  if (orgMembers.data) for (const id of members) if (!memberItems.some((m) => m.value === id)) memberItems.push({ value: id, label: "Former member", keywords: [] });
  // Email needs SMTP on the instance; an existing Email channel keeps its type either way.
  const types = CHANNEL_TYPES.filter((t) => t.value !== "email" || mailEnabled || channel?.type === "email");

  const pickType = (v: ChannelType) => {
    setType(v);
    // Most push channels are for whoever creates them.
    if (v === "push" && members.length === 0 && user && can("tenancy.members.view")) setMembers([user.id]);
  };
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setTest(null);
    const parsed = headers === undefined ? undefined : parseHeaders(headers);
    setHeadersError(parsed === null ? 'must be one "Name: value" per line, each name once' : undefined);
    if (type === "webhook" && parsed === null) return;
    void save.run(async () => {
      const body = email
        ? { name, type, enabled, recipients }
        : push
          ? { name, type, enabled, members }
          : {
              name,
              type,
              enabled,
              ...(!vendor && url.trim() && { url: url.trim() }),
              ...(usesSecret && secret !== undefined && { secret }),
              ...(type === "webhook" && parsed && { headers: parsed }),
              ...(type === "pagerduty" && { region }),
              ...(type === "telegram" && { chatId: chatId.trim(), topicId: topicId ?? 0 }),
            };
      const res = await api<{ channel: Channel }>(`${base}/channels${channel ? `/${channel.id}` : ""}`, { method: channel ? "PUT" : "POST", body });
      // The channel exists now, so a failed product step is reported and the drawer moves on to it.
      for (const m of uses.filter((m) => applyTo.includes(m.id))) {
        try {
          await m.channelDefaults!.apply(org.slug, res.channel.id);
          toast.show({ title: `${m.label}: channel added to the default alerts`, tone: "ok", duration: 4000 });
        } catch (err) {
          toast.show({ title: `${m.label}: could not add the channel`, description: err instanceof Error ? err.message : String(err), tone: "danger" });
        }
      }
      toast.show({ title: "Channel saved", tone: "ok", duration: 4000 });
      onSaved(push && !channel ? res.channel.id : null);
    });
  };
  const runTest = () =>
    void tester.run(async () => {
      setTest(await api<{ ok: boolean; error?: string }>(`${base}/channels/${channel!.id}/test`, { method: "POST" }));
      onTested();
    });

  // The server keeps the URL on update, except across kinds (webhooks, ntfy, each agent), or from a vendor type.
  const urlSaved = !!channel?.host && !VENDOR.includes(channel.type) && urlKind(channel.type) === urlKind(type);
  const secretSaved = channel?.hasSecret && channel.type === type && secret === undefined;

  return (
    <Drawer
      size="lg"
      open
      dirty={dirty}
      onOpenChange={(o) => !o && onClose()}
      title={channel ? "Edit channel" : "New notification channel"}
      description="Channels belong to the organization; alert rules of every product can use them."
      footer={
        <div className="flex w-full flex-wrap items-center gap-2">
          {channel && <IconButton label="Delete channel" icon={<Trash2 />} variant="ghost" onClick={() => setConfirmDelete(true)} className="mr-auto" />}
          {channel && (
            <Button onClick={runTest} loading={tester.busy} disabled={save.busy}>
              <Send aria-hidden /> Send test
            </Button>
          )}
          <Button variant="primary" type="submit" form="channel-form" loading={save.busy} disabled={tester.busy} className={channel ? "" : "ml-auto"}>
            Save channel
          </Button>
        </div>
      }
    >
      <form id="channel-form" onSubmit={submit} className="flex flex-col gap-5" noValidate>
        <ErrorAlert message={save.message} />
        <Field label="Name" error={save.field("name")}>
          <Input value={name} onChange={(ev) => setName(ev.target.value)} maxLength={100} placeholder="#ops-alerts" autoFocus />
        </Field>
        <Field label="Type" error={save.field("type")}>
          <Select value={type} onValueChange={pickType} items={types.map(({ value, label }) => ({ value, label }))} />
        </Field>
        {!mailEnabled && !channel && (
          <p className="-mt-3 text-sm text-ink-2">
            Email is offered once an instance admin has set up SMTP under Account {">"} Instance admin.
          </p>
        )}
        {email && (
          <Field
            label="Recipients"
            hint={`Up to ${MAX_RECIPIENTS} addresses. Press Enter or a comma after each. Each recipient gets their own email.`}
            error={save.field("recipients")}
          >
            <TagInput value={recipients} onValueChange={setRecipients} max={MAX_RECIPIENTS} validate={looksLikeEmail} placeholder="oncall@example.com" />
          </Field>
        )}
        {push && (
          <Field
            label="Members"
            hint={`Up to ${MAX_RECIPIENTS}. Each gets the alerts on the devices where they turned on push under Account > Notifications, and only for projects they can see.`}
            error={save.field("members")}
          >
            <Combobox multiple value={members} onValueChange={setMembers} items={memberItems} loading={can("tenancy.members.view") && orgMembers.state === "loading"} placeholder="Pick members" />
          </Field>
        )}
        {push && !can("tenancy.members.view") && <Alert tone="info">Picking members needs the permission to view the member list. Ask an admin to create this channel.</Alert>}
        {push && orgMembers.error && <Alert tone="danger">{orgMembers.error.message}</Alert>}
        {email && !mailEnabled && channel?.type === "email" && (
          <Alert tone="warn">Email is not configured on this instance any more: notifications to this channel fail until SMTP is set up under Account {">"} Instance admin.</Alert>
        )}
        {type === "pagerduty" && (
          <Field label="Region" hint="Where the account is hosted: EU accounts use the EU API." error={save.field("region")}>
            <Select value={region} onValueChange={(v) => setRegion(v)} items={REGIONS} />
          </Field>
        )}
        {type === "telegram" && (
          <Field
            label="Chat ID"
            hint="A numeric chat ID (groups are negative, supergroups and channels start with -100) or a public channel's @username."
            error={save.field("chatId")}
          >
            <Input mono value={chatId} onChange={(ev) => setChatId(ev.target.value)} placeholder="-1001234567890" autoComplete="off" />
          </Field>
        )}
        {type === "telegram" && (
          <Field
            label="Topic ID"
            hint="Optional. For a group with topics: the topic's number from its link (t.me/c/<chat>/<topic>). Empty posts to the chat itself."
            error={save.field("topicId")}
          >
            <NumberInput min={1} step={1} controls={false} value={topicId} onValueChange={setTopicId} placeholder="None" />
          </Field>
        )}
        {isAgent(type) && <AgentSetup type={type} org={org.slug} />}
        {!email && !push && !vendor && (
          <Field
            label={URL_LABEL[type] ?? "Webhook URL"}
            hint={
              urlSaved
                ? `Saved for ${channel!.host}. Leave empty to keep it.`
                : type === "alphorn"
                  ? "The URL of an Alphorn webhook (…/n/<public ID>). Stored encrypted, never shown again."
                  : type === "ntfy"
                    ? "The server and the topic, on ntfy.sh or your own server. Pick a topic name nobody guesses: on public servers it works like a password. Stored encrypted, never shown again."
                    : "Stored encrypted and never shown again."
            }
            error={save.field("url")}
          >
            <Input type="url" mono value={url} onChange={(ev) => setUrl(ev.target.value)} placeholder={urlSaved ? "Saved URL" : meta.placeholder} autoComplete="off" />
          </Field>
        )}
        {secretMeta && (
          <Field label={secretMeta.label} hint={secretMeta.hint} error={save.field("secret")}>
            <div className="flex gap-2">
              <Input
                mono
                className="min-w-0 flex-1"
                value={secret ?? ""}
                onChange={(ev) => setSecret(ev.target.value)}
                placeholder={secretSaved ? "Saved, leave empty to keep it" : secretMeta.placeholder}
                autoComplete="off"
              />
              {type === "webhook" && (
                <IconButton label="Generate a signing secret" icon={<KeyRound />} onClick={() => setSecret(newSecret())} />
              )}
            </div>
          </Field>
        )}
        {/* Also after a type switch: the server asks for the stored secret again or for clearing it. */}
        {usesSecret && channel?.hasSecret && secret === undefined && !vendor && !isAgent(type) && (
          <div>
            <Button size="sm" variant="ghost" onClick={() => setSecret("")}>
              Remove the saved {type === "webhook" ? "secret" : type === "ntfy" ? "token" : "key"}
            </Button>
          </div>
        )}
        {type === "webhook" && secret && <Alert tone="info">Copy the secret into your receiver now: it is not shown again after saving.</Alert>}
        {type === "webhook" && (
          <Field
            label="Headers"
            hint={
              channel?.headers?.length && headers === undefined
                ? `Saved: ${channel.headers.join(", ")}. Leave empty to keep them.`
                : 'Optional. Sent with every request, for receivers that need a token: one "Name: value" per line. Stored encrypted, never shown again.'
            }
            error={headersError ?? save.field("headers")}
          >
            <Textarea rows={2} className="font-mono" value={headers ?? ""} onChange={(ev) => setHeaders(ev.target.value || undefined)} placeholder="Authorization: Bearer …" autoComplete="off" spellCheck={false} />
          </Field>
        )}
        {type === "webhook" && !!channel?.headers?.length && headers === undefined && (
          <div>
            <Button size="sm" variant="ghost" onClick={() => setHeaders("")}>
              Remove the saved headers
            </Button>
          </div>
        )}
        <Checkbox label="Enabled" checked={enabled} onCheckedChange={(c) => setEnabled(c)} />
        {uses.map((m) => (
          <div key={m.id} className="flex flex-col gap-1">
            <Checkbox
              label={m.channelDefaults!.label}
              checked={applyTo.includes(m.id)}
              onCheckedChange={(on) => setApplyTo((a) => (on ? [...a, m.id] : a.filter((x) => x !== m.id)))}
            />
            <p className="m-0 pl-7 text-sm text-ink-2">{m.channelDefaults!.hint}</p>
          </div>
        ))}
        {test && (
          <Alert tone={test.ok ? "ok" : "danger"} title={!test.ok ? "Test failed" : push ? "Accepted by the push service" : "Test delivered"}>
            {!test.ok
              ? test.error
              : push
                ? "The test is on its way to the members' devices. If one shows nothing, check Do Not Disturb there, then use Send test under Account > Notifications on that device: it tells whether the push arrives."
                : isAgent(type)
                  ? "The agent took it: the test shows up there as a run."
                  : "Check the channel for the test notification."}
          </Alert>
        )}
        <ErrorAlert message={tester.message} />
      </form>
      {channel && (
        <ConfirmDialog
          open={confirmDelete}
          onOpenChange={setConfirmDelete}
          title={`Delete "${channel.name}"?`}
          description="Alert rules using it stop notifying it, and its delivery log is deleted."
          confirmLabel="Delete channel"
          onConfirm={async () => {
            await api(`${base}/channels/${channel.id}`, { method: "DELETE" });
            onDeleted();
          }}
        />
      )}
    </Drawer>
  );
}
