// SPDX-License-Identifier: AGPL-3.0-only

import { type ReactNode, useEffect, useRef, useState } from "react";
import { useBlocker, useNavigate } from "react-router";
import { Building2, FileLock, ShieldBan, SlidersHorizontal } from "lucide-react";
import { Accordion } from "@a31labs/rax/accordion";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Switch } from "@a31labs/rax/switch";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { ActionDialog, actionColumns, type ActionDraft } from "./actions";
import { reputationLabel, ReputationField } from "./reputation";
import { ACTION_TEXT, ActionControl, capitalize, categoryAction, fmtSeconds, LoadError, LoadMore, useApi, useCursorList, useSecurity, withCategoryAction } from "./lib";
import { AGENT_CATEGORIES, type Action, type Coverage, type CoverageCheck, type Overview, type PolicyResponse, type RuleConfig, type RuleInfo } from "./types";

type WouldBlock = Overview["wouldBlock"];
const WOULD_BLOCK_DAYS = 7;

// How fast a rule reacts, by where it runs (key order = the rule table's default order). Every rule
// is set here and needs the app to report; what differs is whether the app refuses the request itself.
const REACTS = {
  sdk: { label: "Instantly", hint: "The SDK in your app refuses the request itself." },
  both: { label: "Instantly", hint: "The SDK in your app refuses the request itself; Pulseward also evaluates the events across your apps and instances." },
  platform: {
    label: "After analysis",
    hint: "Pulseward evaluates the reported events with their history across your apps. A new finding's block reaches your app with its next policy refresh (about a minute).",
  },
} as const;
const whereOrder = (w: RuleInfo["where"]) => Object.keys(REACTS).indexOf(w);

/** The project's policy: each rule's and list's action and thresholds, and the lists the SDKs pull. */
export function PoliciesPage() {
  const s = useSecurity();
  const project = s.project!; // nav `project`: the shell asks for a project first
  const res = useApi<PolicyResponse>(s.projectApi(project.slug, "/policy"));
  const entries = useCursorList<Action>(s.api("/actions", { active: "true" }), "actions");
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  // Remounts Settings with the loaded values: on Discard and once a save has reloaded. A block added
  // below changes the version too, and must not take unsaved edits with it.
  const [mount, setMount] = useState(0);
  const [savedVersion, setSavedVersion] = useState<number | null>(null); // the version a save replaced
  if (savedVersion !== null && res.data && res.data.settings.version !== savedVersion) {
    setSavedVersion(null);
    setMount((n) => n + 1);
  }
  if (res.error && !res.data) return <LoadError title="Could not load the policy" error={res.error} retry={res.reload} />;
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
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      <Settings
        key={mount}
        s={s}
        slug={project.slug}
        data={res.data}
        onSaved={() => {
          setSavedVersion(res.data!.settings.version);
          res.reload();
        }}
        onDiscard={() => setMount((n) => n + 1)}
      />
      <DataTable
        label="Active lists"
        icon={<ShieldBan />}
        title="Block, allow and new sign-in lists"
        description="Active actions of this project. Blocks always apply; the allowlist wins over everything."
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
      <Accordion
        items={[
          {
            value: "document",
            title: "What the SDKs receive",
            content: (
              <div className="flex flex-col gap-3">
                <p className="m-0 text-sm text-ink-2">{`GET /ingest/security/v1/policy, version ${res.data.settings.version}. The SDKs poll every minute with an ETag and keep the last policy when Pulseward is unreachable.`}</p>
                <CodeBlock title="Policy" language="json" code={JSON.stringify(res.data.document, null, 2)} />
              </div>
            ),
          },
        ]}
      />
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

function Settings({ s, slug, data, onSaved, onDiscard }: { s: ReturnType<typeof useSecurity>; slug: string; data: PolicyResponse; onSaved: () => void; onDiscard: () => void }) {
  const toast = useToast();
  const edit = s.can("security.settings.manage");
  const [minutes, setMinutes] = useState(String(data.settings.autoBlockMinutes));
  const [userLink, setUserLink] = useState(data.settings.userLink);
  const [countries, setCountries] = useState(data.settings.blockCountries.join(", "));
  const [storeIp, setStoreIp] = useState(data.settings.storeIp);
  const [allowCountries, setAllowCountries] = useState((data.settings.allowCountries ?? []).join(", "));
  const [countriesAction, setCountriesAction] = useState(data.settings.countriesAction ?? "monitor");
  const [reputation, setReputation] = useState(data.settings.reputation ?? false);
  const [repBlock, setRepBlock] = useState(data.settings.reputationBlock ?? []);
  const [repMonitor, setRepMonitor] = useState(data.settings.reputationMonitor ?? []);
  const [blockAgents, setBlockAgents] = useState(data.settings.blockAgents ?? []);
  const [monitorAgents, setMonitorAgents] = useState(data.settings.monitorAgents ?? []);
  const [agentBlocks, setAgentBlocks] = useState(data.settings.agentBlocks ?? false);
  const [rules, setRules] = useState<Record<string, RuleConfig>>(data.rules);
  const [confirmIp, setConfirmIp] = useState(false);
  const [confirmBlock, setConfirmBlock] = useState("");
  // Unsaved changes: the form differs from what it loaded. The bar at the bottom says so, leaving asks.
  const form = JSON.stringify({ minutes, userLink, countries, storeIp, allowCountries, countriesAction, reputation, repBlock, repMonitor, blockAgents, monitorAgents, agentBlocks, rules });
  const [loaded] = useState(form);
  const dirty = form !== loaded;
  const saved = useRef(false); // saved, Settings remounts once the policy reloads: leaving no longer asks
  const blocker = useBlocker(() => dirty && !saved.current);
  const navigate = useNavigate();
  // What runs after a save started from the leave dialog (go on to where the user was headed).
  const [after, setAfter] = useState<(() => void) | undefined>();
  useEffect(() => {
    if (!dirty) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    addEventListener("beforeunload", warn);
    return () => removeEventListener("beforeunload", warn);
  }, [dirty]);
  // What the settings on Monitor would have blocked lately, for the confirmation before blocking starts.
  const [since] = useState(() => new Date(Date.now() - WOULD_BLOCK_DAYS * 86400e3).toISOString());
  const wouldBlock = useApi<Overview>(s.api("/overview", { from: since, project: slug, env: null })).data?.wouldBlock;
  const effects = () => blockingEffects(data, { minutes: Number(minutes), rules, countriesAction, blockCountries: countries, allowCountries, reputation, repBlock, blockAgents }, wouldBlock);
  // Which of the events the rules count the project reported lately (the Needs column).
  const checks = useApi<Coverage>(s.api("/coverage", { project: slug, env: null })).data?.projects.find((p) => p.project === slug)?.checks;
  const act = useAction();
  const { busy, error: err } = act;
  // Rule table cells have no Field of their own: their errors are listed in the alert.
  const ruleErrors = Object.entries(act.fields).filter(([k]) => k.startsWith("rules."));
  const setRule = (name: string, patch: Partial<RuleConfig>) => setRules((r) => ({ ...r, [name]: { ...r[name]!, ...patch } }));
  const codes = (t: string) => t.split(/[\s,]+/).filter(Boolean);
  const save = (then?: () => void) =>
    act.run(async () => {
      await api(s.projectApi(slug, "/policy"), {
        method: "PUT",
        body: {
          autoBlockMinutes: Number(minutes),
          rules,
          userLink,
          blockCountries: codes(countries),
          allowCountries: codes(allowCountries),
          countriesAction,
          storeIp,
          reputation,
          reputationBlock: repBlock,
          reputationMonitor: repMonitor,
          blockAgents,
          monitorAgents,
          agentBlocks,
        },
      });
      saved.current = true;
      toast.show({ title: "Policy saved", description: "The SDKs pick it up within a minute.", tone: "ok" });
      onSaved();
      then?.();
    });
  // Turning IP storage off deletes the stored IPs for good, starting to block changes what users of
  // the apps see: confirm both first.
  const submit = (then?: () => void) => {
    const e = effects();
    setAfter(() => then);
    if (data.settings.storeIp && !storeIp && data.instanceStoreIp) setConfirmIp(true);
    else if (e) setConfirmBlock(e);
    else void save(then);
  };
  const num = (name: string, key: "limit" | "windowSeconds" | "blockSeconds", label: string) => (
    <Input
      aria-label={`${name} ${label}`}
      className="w-20"
      inputMode="numeric"
      value={String(rules[name]?.[key] ?? "")}
      disabled={!edit || rules[name]?.action === "off"}
      onChange={(e) => setRule(name, { [key]: Number(e.target.value.replace(/\D/g, "")) })}
    />
  );
  return (
    <>
      <Panel
        icon={<SlidersHorizontal />}
        title="Settings"
        description="Every rule and list has its own action. New ones start on Monitor; switch one to Block once its reports look right."
      >
        <div className="flex flex-col gap-6">
          <dl className="m-0 grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]">
            {(["off", "monitor", "block"] as const).map((a) => (
              <div key={a} className="contents">
                <dt className="font-semibold">{capitalize(a)}</dt>
                <dd className="m-0 text-ink-2">{ACTION_TEXT[a]}</dd>
              </div>
            ))}
            <dt className="font-semibold">Manual blocks</dt>
            <dd className="m-0 text-ink-2">Always apply (Active lists below).</dd>
          </dl>
          <Group title="Who gets in" description="Lists applied to guarded requests, each with its action.">
            <div className="grid gap-6 lg:grid-cols-2">
              <Field
                label="Countries"
                error={err?.fields.countriesAction ?? err?.fields.blockCountries ?? err?.fields.allowCountries}
                hint="Country codes (ISO 3166-1 alpha-2, T1 = Tor). Either blocked countries, or allowed countries (any other is caught; requests without a known country pass). Needs a country header your edge sets (Cloudflare cf-ipcountry, Vercel x-vercel-ip-country) configured in the app."
              >
                <div className="flex flex-col gap-3">
                  <ActionControl off={false} label="Countries action" value={countriesAction} disabled={!edit} onChange={(a) => setCountriesAction(a === "block" ? "block" : "monitor")} />
                  <div className="grid gap-3 sm:grid-cols-2">
                    <label className="flex flex-col gap-1 text-sm">
                      Blocked countries
                      <Input mono value={countries} disabled={!edit} onChange={(e) => setCountries(e.target.value)} placeholder="T1, KP" />
                    </label>
                    <label className="flex flex-col gap-1 text-sm">
                      Allowed countries
                      <Input mono value={allowCountries} disabled={!edit} onChange={(e) => setAllowCountries(e.target.value)} placeholder="AT, DE, CH" />
                    </label>
                  </div>
                </div>
              </Field>
              <Field
                label="AI agents"
                error={err?.fields.blockAgents ?? err?.fields.monitorAgents}
                hint="Declared AI agents, recognised by their user agent. Events from them are always tagged with the agent's name."
              >
                <div className="flex flex-col gap-2">
                  {Object.entries(AGENT_CATEGORIES).map(([c, label]) => (
                    <div key={c} className="flex flex-wrap items-center justify-between gap-2">
                      <span>{capitalize(label)}</span>
                      <ActionControl
                        label={`${label} action`}
                        value={categoryAction(c, blockAgents, monitorAgents)}
                        disabled={!edit}
                        onChange={(a) => {
                          const [b, m] = withCategoryAction(c, a, blockAgents, monitorAgents);
                          setBlockAgents(b);
                          setMonitorAgents(m);
                        }}
                      />
                    </div>
                  ))}
                </div>
              </Field>
              <ReputationField
                edit={edit}
                on={reputation}
                setOn={setReputation}
                block={repBlock}
                monitor={repMonitor}
                setLists={(b, m) => {
                  setRepBlock(b);
                  setRepMonitor(m);
                }}
                sources={data.reputationSources ?? []}
                error={err?.fields.reputationBlock ?? err?.fields.reputationMonitor}
              />
              <Field label="Block duration of findings (minutes)" error={err?.fields.autoBlockMinutes} hint="How long a finding of a rule on Block blocks its IP or account, unless the rule sets its own (Block (s) in the rule table).">
                <Input className="w-32" inputMode="numeric" value={minutes} disabled={!edit} onChange={(e) => setMinutes(e.target.value.replace(/\D/g, ""))} />
              </Field>
              <Field
                label="Agents"
                hint={
                  "Off by default. An agent whose API token has the access Security agent may then block the IP or account of an ongoing finding of severity high or critical: up to 24 hours, at most 10 times an hour, never anything on the allowlist or an IP someone signed in from in the last 30 days." +
                  (agentBlocks && checks?.some((c) => c.key === "guarded" && !c.lastSeen) ? " No guarded request was reported in the last 7 days, so blocks may not reach your app: see Connect." : "")
                }
              >
                <Switch label="Agents may block" checked={agentBlocks} disabled={!edit} onCheckedChange={setAgentBlocks} />
              </Field>
            </div>
          </Group>
          <Group title="Data">
            <div className="grid gap-4 lg:grid-cols-2">
              <Field
                label="Link to your app's user page"
                error={err?.fields.userLink}
                hint="Optional. User IDs in Security link there, e.g. https://app.example.com/users/{userId}, so names stay in your app and only signed-in staff see them."
              >
                <Input mono value={userLink} disabled={!edit} onChange={(e) => setUserLink(e.target.value)} placeholder="https://app.example.com/users/{userId}" />
              </Field>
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
          </Group>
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
          else void save(after);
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
          void save(after);
        }}
      />
      <DataTable
        label="Detection rules"
        title="Detection rules"
        description="Each rule counts events your app reports (Needs). Instant rules are refused in the app by the SDK; the others are evaluated by Pulseward across your apps and history, and their blocks reach the app with its next policy refresh."
        rows={data.catalog.toSorted((a, b) => whereOrder(a.where) - whereOrder(b.where))}
        getRowId={(r) => r.name}
        pageSize={1000}
        columns={[
          {
            id: "rule",
            header: "Rule",
            wrap: true,
            cell: (r) => (
              <span className="flex max-w-44 min-w-0 flex-col sm:max-w-none sm:min-w-64">
                <span>{r.title}</span>
                <span className="text-sm text-ink-2">{r.description}</span>
              </span>
            ),
            sortValue: (r) => r.title,
          },
          {
            id: "action",
            header: "Action",
            cell: (r) => <ActionControl label={`${r.name} action`} value={rules[r.name]?.action ?? "off"} block={!r.reportOnly} disabled={!edit} onChange={(a) => setRule(r.name, { action: a, enabled: a !== "off" })} />,
            sortValue: (r) => ["off", "monitor", "block"].indexOf(rules[r.name]?.action ?? "off"),
            firstSort: "desc",
            hideable: true,
          },
          {
            id: "needs",
            hideBelow: "sm",
            header: "Needs",
            wrap: true,
            cell: (r) => <Needs keys={r.needs ?? []} checks={checks} />,
            hideable: true,
          },
          {
            id: "reacts",
            hideBelow: "sm",
            header: "Reacts",
            cell: (r) => (
              <Badge tone={r.where === "platform" ? "info" : "accent"} title={REACTS[r.where].hint}>
                {REACTS[r.where].label}
              </Badge>
            ),
            sortValue: (r) => whereOrder(r.where),
            hideable: true,
          },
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
                disabled={!edit || rules[r.name]?.action === "off"}
                onValueChange={(v) => setRule(r.name, { severity: (v || undefined) as RuleConfig["severity"] })}
                items={[{ value: "", label: defaultSeverity(r) }, ...SEVERITIES.map((v) => ({ value: v, label: v }))]}
              />
            ),
            sortValue: (r) => severityOrder(rules[r.name]?.severity || r.severity),
            firstSort: "desc",
            hideable: true,
          },
          {
            id: "block",
            hideBelow: "sm",
            header: "Block (s)",
            // Platform-only rules: the block of their findings, 0 = the project's duration. Shared rules: the SDK's local block.
            cell: (r) => <span title={r.where === "platform" ? "Block of findings; 0 = the block duration above" : r.where === "both" ? "The SDK's local block; blocks of findings use the duration above" : undefined}>{num(r.name, "blockSeconds", "block")}</span>,
            hideable: true,
          },
        ]}
      />
      {dirty && (
        <div className="sticky bottom-(--rax-shell-bottom,0px) z-1 flex flex-col gap-2 rounded-panel border border-line bg-surface-2 px-4 py-2">
          {(act.message || ruleErrors.length > 0) && (
            <Alert tone="danger" title="Could not save">
              {act.message ?? ruleErrors.map(([k, v]) => `${k.replace(/^rules\./, "")}: ${v}`).join("; ")}
            </Alert>
          )}
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
            <span role="status" className="font-semibold">
              Unsaved changes
            </span>
            <span className="text-sm text-ink-2">They apply once the policy is saved.</span>
            <span className="ml-auto flex gap-2">
              <Button variant="ghost" disabled={busy} onClick={onDiscard}>
                Discard
              </Button>
              <Button variant="primary" loading={busy} onClick={() => submit()}>
                Save policy
              </Button>
            </span>
          </div>
        </div>
      )}
      <Dialog
        open={blocker.state === "blocked"}
        onOpenChange={(o) => !o && blocker.reset?.()}
        title="Save the policy changes?"
        description="You changed the policy without saving it."
        footer={
          <>
            <Button variant="ghost" onClick={() => blocker.reset?.()}>
              Stay
            </Button>
            <Button variant="danger" onClick={() => blocker.proceed?.()}>
              Discard and leave
            </Button>
            <Button
              variant="primary"
              onClick={() => {
                const to = blocker.location!;
                blocker.reset?.();
                submit(() => void navigate(to));
              }}
            >
              Save and leave
            </Button>
          </>
        }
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

/**
 * The events a rule counts, each marked by whether the project reported it in the last 7 days (the
 * coverage checks of the Connect page): a rule that never fires points at what the app does not send.
 */
function Needs({ keys, checks }: { keys: string[]; checks: CoverageCheck[] | undefined }) {
  if (!keys.length)
    return (
      <span className="text-sm text-ink-2" title="No event of the coverage list: see the rule's description.">
        –
      </span>
    );
  return (
    <span className="flex flex-wrap gap-1">
      {keys.map((k) => {
        const c = checks?.find((x) => x.key === k);
        const seen = c?.lastSeen != null;
        return (
          <Badge key={k} tone={!checks ? "neutral" : seen ? "ok" : "warn"} title={c ? `${c.hint} ${seen ? "Reported in the last 7 days." : "Not reported in 7 days."}` : undefined}>
            {c?.label ?? k}
          </Badge>
        );
      })}
    </span>
  );
}

const SEVERITIES = ["low", "medium", "high", "critical"] as const;
const severityOrder = (s: string | undefined) => ["", "low", "medium", "high", "critical"].indexOf(s ?? "");
/** The label of a rule's default severity. */
const defaultSeverity = (r: RuleInfo) => (r.severity ? `Default (${r.severity})` : r.where === "platform" ? "From the SDK" : "Default");

/** What saving newly puts on Block, or "" when nothing: rules, country lists, reputation categories, AI agents. */
function blockingEffects(
  data: PolicyResponse,
  next: { minutes: number; rules: Record<string, RuleConfig>; countriesAction: string; blockCountries: string; allowCountries: string; reputation: boolean; repBlock: string[]; blockAgents: string[] },
  wouldBlock?: WouldBlock,
) {
  const fresh = (now: string[], before: string[]) => now.filter((x) => !before.includes(x));
  const codes = (t: string) => [...new Set(t.toUpperCase().split(/[\s,]+/).filter(Boolean))];
  const parts: string[] = [];
  const rules = data.catalog.filter((r) => next.rules[r.name]?.action === "block" && data.rules[r.name]?.action !== "block");
  const sdk = rules.filter((r) => r.where !== "platform");
  const platform = rules.filter((r) => r.where !== "sdk");
  if (sdk.length) parts.push(`The SDKs refuse requests in real time on ${sdk.map((r) => `${r.title} (${fmtSeconds(next.rules[r.name]!.blockSeconds)})`).join(", ")}.`);
  if (platform.length)
    parts.push(`New findings of ${platform.map((r) => r.title).join(", ")} block their IP or account automatically (for ${fmtSeconds(next.minutes * 60)} unless the rule sets its own duration), also for apps sending events over HTTP without the SDK.`);
  const lists: string[] = [];
  const countriesWere = data.settings.countriesAction === "block";
  if (next.countriesAction === "block") {
    const blocked = countriesWere ? fresh(codes(next.blockCountries), data.settings.blockCountries) : codes(next.blockCountries);
    if (blocked.length) lists.push(`the countries ${blocked.join(", ")}`);
    const allow = codes(next.allowCountries);
    const allowBefore = data.settings.allowCountries ?? [];
    if (allow.length && (!countriesWere || !allowBefore.length || !allowBefore.every((c) => allow.includes(c)))) lists.push(`countries other than ${allow.join(", ")} (requests without a known country pass)`);
  }
  const rep = fresh(next.reputation ? next.repBlock : [], data.settings.reputation ? (data.settings.reputationBlock ?? []) : []);
  if (rep.length) lists.push(`${rep.map(reputationLabel).join(", ")} IPs`);
  const agents = fresh(next.blockAgents, data.settings.blockAgents ?? []);
  if (agents.length) lists.push(agents.map((c) => AGENT_CATEGORIES[c] ?? c).join(", "));
  if (lists.length) parts.push(`Guarded requests from ${lists.join("; ")} are refused.`);
  if (!parts.length) return "";
  if (wouldBlock) {
    parts.push(
      wouldBlock.requests + wouldBlock.findings
        ? `In the last ${WOULD_BLOCK_DAYS} days the settings on Monitor would have blocked ${wouldBlock.requests} ${wouldBlock.requests === 1 ? "request" : "requests"} and ${wouldBlock.findings} ${wouldBlock.findings === 1 ? "finding" : "findings"}, ${wouldBlock.subjects} ${wouldBlock.subjects === 1 ? "IP or account" : "IPs and accounts"}.`
        : `In the last ${WOULD_BLOCK_DAYS} days the settings on Monitor would have blocked nothing.`,
    );
  }
  return `${parts.join(" ")} You can switch any of them back to Monitor at any time.`;
}

/** A titled group of fields inside the settings panel. */
function Group({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-4 border-t border-line pt-4 first-of-type:border-t-0 first-of-type:pt-0" aria-label={title}>
      <div>
        <h3 className="m-0 text-base font-semibold">{title}</h3>
        {description && <p className="m-0 text-sm text-ink-2">{description}</p>}
      </div>
      {children}
    </section>
  );
}
