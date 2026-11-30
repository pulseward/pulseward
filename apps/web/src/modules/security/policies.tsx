// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Building2, FileLock, ShieldBan, SlidersHorizontal } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable } from "@a31labs/rax/data-table";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { ActionDialog, actionColumns, type ActionDraft } from "./actions";
import { reputationLabel, ReputationField } from "./reputation";
import { fmtSeconds, LoadError, LoadMore, useApi, useCursorList, useSecurity } from "./lib";
import type { Action, Overview, PolicyResponse, RuleConfig, RuleInfo } from "./types";

type WouldBlock = Overview["wouldBlock"];
const WOULD_BLOCK_DAYS = 7;

const WHERE = { sdk: "In the app (SDK)", platform: "Platform", both: "SDK and platform" } as const;

/** The project's policy: mode, rule thresholds, auto block, and the lists the SDKs pull. */
export function PoliciesPage() {
  const s = useSecurity();
  const project = s.project!; // nav `project`: the shell asks for a project first
  const res = useApi<PolicyResponse>(s.projectApi(project.slug, "/policy"));
  const entries = useCursorList<Action>(s.api("/actions", { active: "true" }), "actions");
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  if (res.error) return <LoadError title="Could not load the policy" error={res.error} retry={res.reload} />;
  if (!res.data) return <Skeleton width="100%" className="h-64" />;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<FileLock />}
        title={`Policy of ${project.name}`}
        actions={
          s.can("security.actions.manage") && (
            <Button variant="primary" onClick={() => setDraft({})}>
              Block or allow
            </Button>
          )
        }
      />
      <Settings key={res.data.settings.version} s={s} slug={project.slug} data={res.data} onSaved={res.reload} />
      <DataTable
        label="Active lists"
        icon={<ShieldBan />}
        title="Block, allow and new sign-in lists"
        description="Active actions of this project. Blocks apply in every mode; the allowlist wins over everything."
        rows={entries.rows}
        columns={actionColumns(s, () => (entries.reload(), res.reload()))}
        getRowId={(a) => a.id}
        state={entries.state}
        error={entries.error?.message}
        onRetry={entries.reload}
        pageSize={1000}
        empty={{ title: "Nothing listed", description: "Block an IP or account here or from a finding." }}
      />
      <LoadMore list={entries} />
      <Panel title="What the SDKs receive" description={`GET /ingest/security/v1/policy, version ${res.data.settings.version}. The SDKs poll every minute with an ETag and keep the last policy when Pulseward is unreachable.`}>
        <CodeBlock title="Policy" language="json" code={JSON.stringify(res.data.document, null, 2)} />
      </Panel>
      {draft && (
        <ActionDialog
          s={s}
          projects={[project.slug]}
          draft={draft}
          onClose={() => setDraft(null)}
          onDone={() => {
            setDraft(null);
            entries.reload();
            res.reload();
          }}
        />
      )}
    </div>
  );
}

function Settings({ s, slug, data, onSaved }: { s: ReturnType<typeof useSecurity>; slug: string; data: PolicyResponse; onSaved: () => void }) {
  const toast = useToast();
  const edit = s.can("security.settings.manage");
  const [mode, setMode] = useState(data.settings.mode);
  const [autoBlock, setAutoBlock] = useState(data.settings.autoBlock);
  const [minutes, setMinutes] = useState(String(data.settings.autoBlockMinutes));
  const [userLink, setUserLink] = useState(data.settings.userLink);
  const [countries, setCountries] = useState(data.settings.blockCountries.join(", "));
  const [storeIp, setStoreIp] = useState(data.settings.storeIp);
  const [allowCountries, setAllowCountries] = useState((data.settings.allowCountries ?? []).join(", "));
  const [reputation, setReputation] = useState(data.settings.reputation ?? false);
  const [repBlock, setRepBlock] = useState(data.settings.reputationBlock ?? []);
  const [rules, setRules] = useState<Record<string, RuleConfig>>(data.rules);
  const [confirmIp, setConfirmIp] = useState(false);
  const [confirmBlock, setConfirmBlock] = useState("");
  // What enforce would have blocked lately, for the confirmation before blocking starts.
  const [since] = useState(() => new Date(Date.now() - WOULD_BLOCK_DAYS * 86400e3).toISOString());
  const wouldBlock = useApi<Overview>(s.api("/overview", { from: since, project: slug, env: null })).data?.wouldBlock;
  const effects = () => [blockingEffects(data, { mode, autoBlock, minutes: Number(minutes), rules }, wouldBlock), reputationEffects(data, reputation, repBlock), allowEffects(data, allowCountries)].filter(Boolean).join(" ");
  const act = useAction();
  const { busy, error: err } = act;
  // Rule table cells have no Field of their own: their errors are listed in the alert.
  const ruleErrors = Object.entries(act.fields).filter(([k]) => k !== "autoBlockMinutes" && k !== "userLink" && k !== "blockCountries" && k !== "allowCountries" && k !== "reputationBlock");
  const setRule = (name: string, patch: Partial<RuleConfig>) => setRules((r) => ({ ...r, [name]: { ...r[name]!, ...patch } }));
  const save = () =>
    act.run(async () => {
    await api(s.projectApi(slug, "/policy"), { method: "PUT", body: { mode, autoBlock, autoBlockMinutes: Number(minutes), rules, userLink, blockCountries: countries.split(/[\s,]+/).filter(Boolean), storeIp, allowCountries: allowCountries.split(/[\s,]+/).filter(Boolean), reputation, reputationBlock: repBlock } });
    toast.show({ title: "Policy saved", description: "The SDKs pick it up within a minute.", tone: "ok" });
    onSaved();
    });
  const num = (name: string, key: keyof Omit<RuleConfig, "enabled">, label: string) => (
    <Input
      aria-label={`${name} ${label}`}
      className="w-20"
      inputMode="numeric"
      value={String(rules[name]?.[key] ?? "")}
      disabled={!edit}
      onChange={(e) => setRule(name, { [key]: Number(e.target.value.replace(/\D/g, "")) })}
    />
  );
  return (
    <>
      <Panel
        icon={<SlidersHorizontal />}
        title="Settings"
        description="Monitor: the SDKs detect and report but never block on their own rules. Enforce: they block in real time. Manual blocks apply in both modes."
        footer={
          edit && (
            // Turning IP storage off deletes the stored IPs for good, starting to block changes what
            // users of the apps see: confirm both first.
            <Button
              variant="primary"
              loading={busy}
              onClick={() => {
                const e = effects();
                if (data.settings.storeIp && !storeIp && data.instanceStoreIp) setConfirmIp(true);
                else if (e) setConfirmBlock(e);
                else void save();
              }}
            >
              Save policy
            </Button>
          )
        }
      >
        <div className="flex flex-col gap-4">
          {(act.message || ruleErrors.length > 0) && (
            <Alert tone="danger" title="Could not save">
              {act.message ?? ruleErrors.map(([k, v]) => `${k.replace(/^rules\./, "")}: ${v}`).join("; ")}
            </Alert>
          )}
          <SegmentedControl
            label="Mode"
            value={mode}
            onValueChange={(v) => edit && setMode(v)}
            disabled={!edit}
            items={[
              { value: "monitor", label: "Monitor" },
              { value: "enforce", label: "Enforce" },
            ]}
          />
          <Switch label="Automatically block the IP or account of new findings of rules with Auto block on (enforce mode only)" checked={autoBlock} onCheckedChange={setAutoBlock} disabled={!edit} />
          {autoBlock && (
            <Field label="Automatic block duration (minutes)" error={err?.fields.autoBlockMinutes} hint="For rules without a block duration of their own (platform rules: Block in the rule table).">
              <Input className="w-32" inputMode="numeric" value={minutes} disabled={!edit} onChange={(e) => setMinutes(e.target.value.replace(/\D/g, ""))} />
            </Field>
          )}
          <Field
            label="Link to your app's user page"
            error={err?.fields.userLink}
            hint="Optional. User IDs in Security link there, e.g. https://app.example.com/users/{userId}, so names stay in your app and only signed-in staff see them."
          >
            <Input mono value={userLink} disabled={!edit} onChange={(e) => setUserLink(e.target.value)} placeholder="https://app.example.com/users/{userId}" />
          </Field>
          <Field
            label="Blocked countries"
            error={err?.fields.blockCountries}
            hint="Optional. Country codes (ISO 3166-1 alpha-2, T1 = Tor) refused on guarded requests in every mode. Needs a country header your edge sets (Cloudflare cf-ipcountry, Vercel x-vercel-ip-country) configured in the app."
          >
            <Input mono className="sm:w-80" value={countries} disabled={!edit} onChange={(e) => setCountries(e.target.value)} placeholder="T1, KP" />
          </Field>
          <Field
            label="Allowed countries"
            error={err?.fields.allowCountries}
            hint="Optional, instead of blocked countries. When set, guarded requests from any other country are refused in every mode. Requests without a known country pass, so a missing country header never locks everyone out."
          >
            <Input mono className="sm:w-80" value={allowCountries} disabled={!edit} onChange={(e) => setAllowCountries(e.target.value)} placeholder="AT, DE, CH" />
          </Field>
          <ReputationField edit={edit} on={reputation} setOn={setReputation} block={repBlock} setBlock={setRepBlock} sources={data.reputationSources ?? []} error={err?.fields.reputationBlock} />
          <Field
            label="Privacy"
            hint={
              !data.instanceStoreIp
                ? "This instance stores only a keyed hash of IP addresses (PULSEWARD_SECURITY_STORE_IP=false)."
                : storeIp
                  ? "Events keep the IP address in plain text. Turn off to store only a keyed hash; findings and blocks keep their IP, since blocking needs it."
                  : data.settings.storeIp
                    ? "Saving removes the IP addresses already stored in this project's events."
                    : "Events keep only a keyed hash of the IP address. Findings and blocks keep their IP, since blocking needs it."
            }
          >
            <Checkbox label="Store IP addresses in plain text" checked={storeIp && data.instanceStoreIp} onCheckedChange={setStoreIp} disabled={!edit || !data.instanceStoreIp} />
          </Field>
        </div>
      </Panel>
      <OrgAutoBlock s={s} on={data.orgAutoBlock} onSaved={onSaved} />
      <ConfirmDialog
        open={confirmIp}
        onOpenChange={setConfirmIp}
        title="Stop storing IP addresses?"
        description="Saving removes the IP addresses already stored in this project's events. This cannot be undone. Findings and blocks keep their IP."
        confirmLabel="Remove IPs and save"
        onConfirm={() => {
          setConfirmIp(false);
          const e = effects();
          if (e) setConfirmBlock(e);
          else void save();
        }}
      />
      <ConfirmDialog
        open={confirmBlock !== ""}
        onOpenChange={(o) => !o && setConfirmBlock("")}
        title="Start blocking?"
        description={confirmBlock}
        confirmLabel="Save and block"
        onConfirm={() => {
          setConfirmBlock("");
          void save();
        }}
      />
      <DataTable
        label="Detection rules"
        title="Detection rules"
        description="One rule format for both tiers: the SDK applies its rules in the app in real time, the platform correlates across your apps."
        rows={data.catalog}
        getRowId={(r) => r.name}
        pageSize={1000}
        columns={[
          {
            id: "rule",
            header: "Rule",
            wrap: true,
            cell: (r) => (
              <span className="flex max-w-44 min-w-0 flex-col sm:max-w-80">
                <span>{r.title}</span>
                <span className="text-sm text-ink-2">{r.description}</span>
              </span>
            ),
            sortValue: (r) => r.title,
          },
          { id: "where", hideBelow: "sm", header: "Runs", cell: (r) => <Badge tone={r.where === "platform" ? "info" : "accent"}>{WHERE[r.where]}</Badge>, sortValue: (r) => WHERE[r.where], hideable: true },
          { id: "on", header: "On", cell: (r) => <Switch aria-label={`${r.name} enabled`} checked={rules[r.name]?.enabled ?? false} disabled={!edit} onCheckedChange={(v) => setRule(r.name, { enabled: v })} />, sortValue: (r) => (rules[r.name]?.enabled ? 1 : 0), firstSort: "desc", hideable: true },
          { id: "limit", header: "Limit", cell: (r) => num(r.name, "limit", "limit"), hideable: true },
          { id: "window", hideBelow: "sm", header: "Window (s)", cell: (r) => <span title={fmtSeconds(rules[r.name]?.windowSeconds ?? 0)}>{num(r.name, "windowSeconds", "window")}</span>, hideable: true },
          {
            id: "severity",
            hideBelow: "sm",
            header: "Severity",
            cell: (r) => (
              <Select
                aria-label={`${r.name} severity`}
                className="w-36"
                value={rules[r.name]?.severity ?? ""}
                disabled={!edit}
                onValueChange={(v) => {
                  const severity = (v || undefined) as RuleConfig["severity"];
                  // Auto block at its default follows the severity's default (the server stores it as the default).
                  const follows = r.where !== "sdk" && rules[r.name]?.autoBlock === autoBlockDefault(r, rules[r.name]?.severity);
                  setRule(r.name, { severity, ...(follows && { autoBlock: autoBlockDefault(r, severity) }) });
                }}
                items={[{ value: "", label: defaultSeverity(r) }, ...SEVERITIES.map((v) => ({ value: v, label: v }))]}
              />
            ),
            sortValue: (r) => severityOrder(rules[r.name]?.severity || r.severity),
            firstSort: "desc",
            hideable: true,
          },
          {
            id: "autoBlock",
            hideBelow: "sm",
            header: "Auto block",
            cell: (r) => (r.where === "sdk" ? "–" : <Switch aria-label={`${r.name} automatic block`} checked={rules[r.name]?.autoBlock ?? false} disabled={!edit} onCheckedChange={(v) => setRule(r.name, { autoBlock: v })} />),
            sortValue: (r) => (r.where === "sdk" ? -1 : rules[r.name]?.autoBlock ? 1 : 0),
            firstSort: "desc",
            hideable: true,
          },
          {
            id: "block",
            hideBelow: "sm",
            header: "Block (s)",
            // Platform-only rules: their automatic block, 0 = the project's duration. Shared rules: the SDK's local block.
            cell: (r) => <span title={r.where === "platform" ? "Automatic block of findings; 0 = the automatic block duration above" : r.where === "both" ? "The SDK's local block; automatic blocks of findings use the duration above" : undefined}>{num(r.name, "blockSeconds", "block")}</span>,
            hideable: true,
          },
        ]}
      />
    </>
  );
}

/**
 * The org's opt-in for automatic blocks across projects (an immediate setting, saved on toggle):
 * without it a finding spanning several projects blocks only in the project that raised it.
 */
function OrgAutoBlock({ s, on, onSaved }: { s: ReturnType<typeof useSecurity>; on: boolean; onSaved: () => void }) {
  const toast = useToast();
  const [value, setValue] = useState(on);
  const act = useAction();
  const set = (v: boolean) =>
    act.run(async () => {
      await api(s.entityApi("/org-policy"), { method: "PUT", body: { autoBlockOrgWide: v } });
      setValue(v);
      toast.show({ title: v ? "Automatic blocks apply across projects" : "Automatic blocks stay in their project", tone: "ok" });
      onSaved();
    });
  return (
    <Panel
      icon={<Building2 />}
      title={`Organization: ${s.org.name}`}
      description="Applies to the automatic blocks of every project. Saved immediately, no need to save the policy."
    >
      <div className="flex flex-col gap-2">
        <Switch
          label="Block across all projects when an attack spans several (otherwise only in the project that raised the finding)"
          checked={value}
          disabled={!s.canAll("security.settings.manage") || act.busy}
          onCheckedChange={(v) => void set(v)}
        />
        {act.message && <p className="m-0 text-sm text-danger-ink">{act.message}</p>}
      </div>
    </Panel>
  );
}

const SEVERITIES = ["low", "medium", "high", "critical"] as const;
const severityOrder = (s: string | undefined) => ["", "low", "medium", "high", "critical"].indexOf(s ?? "");
/** Auto block's default for a severity: high and critical (no severity: the SDK's, checked per finding). Mirrors defaultAutoBlock in model.go. */
const autoBlockDefault = (r: RuleInfo, severity: string | undefined) => {
  const sev = severity || r.severity;
  return !sev || sev === "high" || sev === "critical";
};
/** The label of a rule's default severity. */
const defaultSeverity = (r: RuleInfo) => (r.severity ? `Default (${r.severity})` : r.where === "platform" ? "From the SDK" : "Default");

/**
 * What saving starts to block, or "" when it starts nothing: switching to enforce (the SDKs block on
 * their enabled rules) or turning on automatic blocks while enforcing.
 */
function blockingEffects(data: PolicyResponse, next: { mode: string; autoBlock: boolean; minutes: number; rules: Record<string, RuleConfig> }, wouldBlock?: WouldBlock) {
  const enforcing = next.mode === "enforce" && data.settings.mode !== "enforce";
  const autoOn = next.mode === "enforce" && next.autoBlock && (!data.settings.autoBlock || enforcing);
  const parts: string[] = [];
  if (enforcing) {
    const sdk = data.catalog.filter((r) => r.where !== "platform" && next.rules[r.name]?.enabled && (next.rules[r.name]?.blockSeconds ?? 0) > 0);
    parts.push(
      sdk.length
        ? `The SDKs start blocking in real time on their enabled rules: ${sdk.map((r) => `${r.title} (${fmtSeconds(next.rules[r.name]!.blockSeconds)})`).join(", ")}.`
        : "The SDKs block in real time, but no SDK rule with a block duration is enabled.",
    );
  }
  if (autoOn) {
    const auto = data.catalog.filter((r) => r.where !== "sdk" && next.rules[r.name]?.enabled && next.rules[r.name]?.autoBlock);
    parts.push(
      auto.length
        ? `New findings of ${auto.length} ${auto.length === 1 ? "rule" : "rules"} with Auto block block their IP or account automatically (for ${fmtSeconds(next.minutes * 60)} unless the rule sets its own duration). Apps sending events over HTTP without the SDK get only these platform blocks.`
        : "Automatic blocks are on, but no enabled rule has Auto block.",
    );
  }
  else if (enforcing) parts.push("Apps sending events over HTTP without the SDK block nothing on their own: only automatic blocks of findings (off) reach them.");
  if (!parts.length) return "";
  if (wouldBlock) {
    parts.push(
      wouldBlock.requests + wouldBlock.findings
        ? `In the last ${WOULD_BLOCK_DAYS} days enforce mode would have blocked ${wouldBlock.requests} ${wouldBlock.requests === 1 ? "request" : "requests"} by SDK rules and ${wouldBlock.findings} ${wouldBlock.findings === 1 ? "finding" : "findings"} automatically, ${wouldBlock.subjects} ${wouldBlock.subjects === 1 ? "IP or account" : "IPs and accounts"} (with the settings of that time).`
        : `In the last ${WOULD_BLOCK_DAYS} days enforce mode would have blocked nothing.`,
    );
  }
  return `${parts.join(" ")} Manual blocks apply as before; you can switch back to monitor at any time.`;
}

/** What saving starts to block by IP reputation (in every mode), or "". */
function reputationEffects(data: PolicyResponse, on: boolean, block: string[]) {
  const before = data.settings.reputation ? (data.settings.reputationBlock ?? []) : [];
  const added = on ? block.filter((c) => !before.includes(c)) : [];
  if (!added.length) return "";
  return `Guarded requests from ${added.map(reputationLabel).join(", ")} IPs are refused in every mode, also in monitor mode.`;
}

/** The allowed countries newly refuse countries: the list is new or lost entries. */
function allowEffects(data: PolicyResponse, text: string) {
  const next = text.toUpperCase().split(/[\s,]+/).filter(Boolean);
  const before = data.settings.allowCountries ?? [];
  if (!next.length || (before.length && before.every((c) => next.includes(c)))) return "";
  return `Guarded requests from countries other than ${[...new Set(next)].join(", ")} are refused in every mode, also in monitor mode (requests without a known country pass).`;
}
