// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { SelectionBar } from "@a31labs/rax/selection-bar";
import { Link, useNavigate, useParams } from "react-router";
import { Ban, ListChecks, ShieldAlert, TriangleAlert } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { FilterChips } from "@a31labs/rax/chip-group";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { MultiSelect, Select } from "@a31labs/rax/select";
import { useToast } from "@a31labs/rax/toast";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api, withQuery } from "@/kernel/api";
import { useDebouncedParam } from "@/kernel/url-state";
import { DetailFallback, useAction } from "@/kernel/data";
import { CommentsPanel, type Comment } from "@/kernel/comments";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { AiActions } from "@/kernel/ai-actions";
import { Copyable } from "@/kernel/copy";
import { findingMarkdown, findingsMarkdown } from "./ai";
import { ActionDialog, actionColumns, DURATIONS, type ActionDraft } from "./actions";
import { EventList } from "./events";
import { AccountLink, capitalize, count, countryName, FilterLink, fmt, fmtSeconds, IpLink, ipTarget, LoadMore, ModeNote, personName, RESPONSE_LABEL, ResponseBadge, responseText, SeverityBadge, severityRank, STATUS_LABEL, StatusBadge, type Sec, useApi, useCursorList, useParam, useSecurity } from "./lib";
import type { Finding, FindingDetail, FindingResponse, FindingStatus, RuleInfo } from "./types";


export const subject = (s: Sec, f: Finding) => (f.subjectKind === "ip" ? <IpLink s={s} ip={f.ip} hash={f.subject} /> : <AccountLink s={s} account={f.subject} />);

export function findingColumns(s: Sec): Column<Finding>[] {
  return [
    {
      id: "title",
      header: "Finding",
      cell: (f) => (
        <span className="flex max-w-44 min-w-0 flex-col sm:max-w-md">
          <span className="truncate" title={f.title}>
            {f.title}
          </span>
          {/* The short ID names the raising project; more projects follow it. */}
          <span className="truncate text-sm font-normal text-ink-2" title={`${f.shortId} · ${f.projects.join(", ") || f.project} · ${f.rule}`}>
            <span className="font-mono">{f.shortId}</span>
            {f.projects.length > 1 && ` · ${f.projects.join(", ")}`} · {f.rule}
          </span>
          {/* The Subject column is hidden below md: name the attacked IP or account here instead, as
              text: this cell is the row's link (rowHref), and a link inside it is invalid HTML. */}
          <span className="truncate text-sm font-normal md:hidden">{f.subjectKind === "ip" ? f.ip || f.subject : f.subject}</span>
        </span>
      ),
      sortValue: (f) => f.title,
    },
    { id: "severity", header: "Severity", cell: (f) => <SeverityBadge severity={f.severity} />, sortValue: (f) => severityRank(f.severity), firstSort: "desc", hideable: true },
    { id: "subject", hideBelow: "md", header: "Subject", cell: (f) => subject(s, f), sortValue: (f) => (f.subjectKind === "ip" ? f.ip || f.subject : f.subject), hideable: true },
    {
      id: "status",
      hideBelow: "sm",
      header: "Status",
      // The response (what was done) sits under the triage status: a column of its own pushes the table past 1440 px.
      cell: (f) => (
        <span className="flex flex-col items-start gap-1">
          <StatusBadge status={f.status} />
          <ResponseBadge response={f.response} />
        </span>
      ),
      sortValue: (f) => STATUS_LABEL[f.status],
      hideable: true,
    },
    { id: "events", hideBelow: "sm", header: "Events", numeric: true, cell: (f) => fmt(f.eventCount), sortValue: (f) => f.eventCount, firstSort: "desc", hideable: true },
    { id: "last", hideBelow: "sm", header: "Last seen", cell: (f) => <RelativeTime date={f.lastSeen} />, sortValue: (f) => f.lastSeen, firstSort: "desc", hideable: true },
  ];
}

const byLabel = (a: { label: string }, b: { label: string }) => a.label.localeCompare(b.label);

export function FindingsPage() {
  const s = useSecurity();
  const navigate = useNavigate();
  const { params, set } = useParam();
  const [query, setQuery, applied] = useDebouncedParam("q");
  // ponytail: the default is "open" (needs action); "active" (older links) means open + acknowledged, "all" means no filter.
  const status = params.get("status") ?? "open";
  const statuses = (status === "active" ? "open,acknowledged" : status === "all" ? "" : status).split(",").filter(Boolean) as FindingStatus[];
  const severity = params.get("severity") ?? "";
  const rule = params.get("rule") ?? "";
  const assignee = params.get("assignee") ?? "";
  const response = params.get("response") ?? "";
  const wouldBlock = params.get("wouldBlock") === "true";
  // from/to: created in that range (the overview's would-block link).
  const created = params.get("from") || params.get("to") ? { from: params.get("from"), to: params.get("to") } : null;
  const listPath = s.api("/findings", { status, severity, rule, assignee, response, q: applied.trim() || null, ip: params.get("ip"), account: params.get("account"), wouldBlock: wouldBlock ? "true" : null, ...created });
  const list = useCursorList<Finding>(listPath, "findings");
  const catalog = useApi<{ rules: RuleInfo[] }>(s.entityApi("/detection-rules"));
  const rules = (catalog.data?.rules ?? []).map((r) => ({ value: r.name, label: r.title }));
  if (rule && !rules.some((r) => r.value === rule)) rules.push({ value: rule, label: capitalize(rule) });
  const ruleItems = [{ value: "", label: "All rules" }, ...rules.sort(byLabel)];
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // A new filter or scope clears the selection, so bulk actions never hit hidden findings.
  const [selectedFor, setSelectedFor] = useState(listPath);
  if (selectedFor !== listPath) {
    setSelectedFor(listPath);
    setSelected(new Set());
  }
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<TriangleAlert />}
        title="Findings"
        actions={
          <>
            <AiActions org={s.org.slug} prompt="analyze" />
            <CopyForAI getText={() => findingsMarkdown(list.rows, { scope: s.scopeName, filters: { status, severity, rule, assignee, response, search: applied, ip: params.get("ip") ?? "", account: params.get("account") ?? "" } })} />
          </>
        }
      />
      {/* On phones the filters pair up: half the row minus half of FilterBar's 12px gap. */}
      <FilterBar
        query={query}
        onQueryChange={setQuery}
        placeholder="Title, rule, ID, IP, user ID or email"
        active={[params.get("status"), severity, rule, assignee, response].filter(Boolean).length}
      >
        <MultiSelect
          aria-label="Status"
          className="w-[calc(50%-6px)] sm:w-48"
          value={statuses}
          onValueChange={(v) => set({ status: v.length ? v.join(",") : "all" })}
          placeholder="All statuses"
          items={(Object.keys(STATUS_LABEL) as FindingStatus[]).map((k) => ({ value: k, label: STATUS_LABEL[k] })).sort(byLabel)}
        />
        <Select
          aria-label="Severity"
          className="w-[calc(50%-6px)] sm:w-40"
          value={severity}
          onValueChange={(v) => set({ severity: v || null })}
          items={[{ value: "", label: "All severities" }, ...["critical", "high", "low", "medium"].map((v) => ({ value: v, label: capitalize(v) }))]}
        />
        <Select aria-label="Rule" className="w-[calc(50%-6px)] sm:w-48" value={rule} onValueChange={(v) => set({ rule: v || null })} items={ruleItems} />
        <Select
          aria-label="Assignee"
          className="w-[calc(50%-6px)] sm:w-40"
          value={assignee}
          onValueChange={(v) => set({ assignee: v || null })}
          items={[
            { value: "", label: "Anyone" },
            { value: "me", label: "Assigned to me" },
          ]}
        />
        <Select
          aria-label="Response"
          className="w-[calc(50%-6px)] sm:w-44"
          value={response}
          onValueChange={(v) => set({ response: v || null })}
          items={[{ value: "", label: "Any response" }, ...(Object.keys(RESPONSE_LABEL) as FindingResponse[]).map((k) => ({ value: k, label: RESPONSE_LABEL[k] })).sort(byLabel)]}
        />
        <FilterChips
          items={[...(["ip", "account"] as const).flatMap((k) => (params.get(k) ? [{ value: k, label: `${k === "ip" ? "IP" : "Account"} ${params.get(k)}` }] : [])), ...(wouldBlock ? [{ value: "wouldBlock", label: "Would have been blocked" }] : []), ...(created ? [{ value: "created", label: "Created in the selected range" }] : [])]}
          onRemove={(k) => set(k === "created" ? { from: null, to: null } : { [k]: null })}
        />
      </FilterBar>
      <DataTable
        label="Findings"
        resizable
        storageKey="security.findings"
        rows={list.rows}
        columns={findingColumns(s)}
        getRowId={(f) => f.id}
        selectable={s.can("security.findings.manage")}
        selected={selected}
        onSelectedChange={setSelected}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(f) => s.href(`/findings/${f.shortId}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No findings", description: "Nothing matches. Detections across your apps appear here." }}
      />
      <LoadMore list={list} />
      <FindingBulkActions s={s} rows={list.rows} selected={selected} onClear={() => setSelected(new Set())} onDone={list.reload} />
    </div>
  );
}

/** Bulk triage of the selected findings: block, status, assign to me, unassign, delete. Rows of projects without the permission are skipped by the server. */
function FindingBulkActions({ s, rows, selected, onClear, onDone }: { s: Sec; rows: Finding[]; selected: Set<string>; onClear: () => void; onDone: () => void }) {
  const act = useAction();
  const toast = useToast();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const ids = [...selected];
  const chosen = rows.filter((f) => selected.has(f.id));
  const [blocking, setBlocking] = useState(false);
  const blockable = chosen.filter((f) => blockProjects(s, f).length > 0);
  const canDelete = chosen.some((f) => s.canIn(f.project, "security.settings.manage"));
  const busy = act.running;
  const update = async (ids: string[], body: { status?: FindingStatus; assignee?: string }) => {
    const res = await api<{ updated: number; skipped: number }>(s.entityApi("/findings"), { method: "PATCH", body: { ids, ...body } });
    if (res.skipped > 0)
      toast.show({ title: `${fmt(res.updated)} updated, ${fmt(res.skipped)} skipped`, description: "Skipped findings are in projects where you may not triage, or reopening them would duplicate an open finding.", tone: "warn" });
    onClear();
    onDone();
  };
  const patch = (key: string, body: { status?: FindingStatus; assignee?: string }) => act.run(() => update(ids, body), key);
  const button = (key: string, label: string, body: { status?: FindingStatus; assignee?: string }) => (
    <Button size="sm" onClick={() => void patch(key, body)} loading={busy === key} disabled={busy !== null && busy !== key}>
      {label}
    </Button>
  );
  return (
    <>
      <SelectionBar count={selected.size} onClear={onClear} label={selected.size === 1 ? "finding selected" : "findings selected"} sticky>
        {blockable.length > 0 && (
          <Button size="sm" variant="primary" tone="danger" onClick={() => setBlocking(true)} disabled={busy !== null}>
            Block
          </Button>
        )}
        {button("acknowledged", "Acknowledge", { status: "acknowledged" })}
        {button("resolved", "Resolve", { status: "resolved" })}
        {button("dismissed", "Dismiss", { status: "dismissed" })}
        {button("false_positive", "False positive", { status: "false_positive" })}
        {button("open", "Reopen", { status: "open" })}
        {button("me", "Assign to me", { assignee: "me" })}
        {button("unassign", "Unassign", { assignee: "" })}
        {canDelete && (
          <Button size="sm" variant="danger" onClick={() => setConfirmDelete(true)} disabled={busy !== null}>
            Delete
          </Button>
        )}
      </SelectionBar>
      {act.error && <Alert tone="danger">{act.error.message}</Alert>}
      {blocking && (
        <BulkBlockDialog
          s={s}
          findings={blockable}
          skipped={chosen.length - blockable.length}
          onResolve={(ids) => update(ids, { status: "resolved" })}
          onClose={(blocked) => {
            setBlocking(false);
            if (blocked) onDone();
          }}
        />
      )}
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={`Delete ${fmt(selected.size)} ${selected.size === 1 ? "finding" : "findings"}?`}
        description="The findings and their evidence are deleted for good; actions taken on them stay. A deleted false positive no longer keeps its rule quiet, so the same activity can raise a new finding."
        confirmLabel="Delete findings"
        onConfirm={() =>
          act.run(async () => {
            await api(withQuery(s.entityApi("/findings"), { ids: ids.join(",") }), { method: "DELETE" });
            onClear();
            onDone();
          }, "delete")
        }
      />
    </>
  );
}

/** The projects a finding's subject can be blocked in: where it was seen and the user may act; none when its IP is not stored. */
const blockProjects = (s: Sec, f: Finding) =>
  f.subjectKind === "ip" && !f.ip ? [] : s.projectsWith("security.actions.manage", [...new Set([f.project, ...f.projects])].filter(Boolean));

/** Blocks the subjects of the selected findings, each once per project, then resolves the findings. */
function BulkBlockDialog({ s, findings, skipped, onResolve, onClose }: { s: Sec; findings: Finding[]; skipped: number; onResolve: (ids: string[]) => Promise<void>; onClose: (blocked: boolean) => void }) {
  const act = useAction();
  const toast = useToast();
  const [minutes, setMinutes] = useState("60");
  const [resolve, setResolve] = useState(true);
  const [done, setDone] = useState<ReadonlySet<string>>(new Set()); // kept across a retry after an error, so nothing is blocked twice
  const targets = new Map(
    findings.flatMap((f) => {
      const target = f.subjectKind === "ip" ? ipTarget(f.ip) : { kind: "account" as const, value: f.subject };
      return blockProjects(s, f).map((project) => [`${project} ${target.kind} ${target.value}`, { project, body: { type: "block", ...target, findingId: f.id, reason: f.title } }] as const);
    }),
  );
  const subjects = new Set([...targets.values()].map((t) => `${t.body.kind} ${t.body.value}`)).size;
  const submit = () =>
    act.run(async () => {
      for (const [key, { project, body }] of targets) {
        if (done.has(key)) continue;
        await api(s.projectApi(project, "/actions"), { method: "POST", body: { ...body, minutes: minutes === "never" ? null : Number(minutes) } });
        setDone((d) => new Set(d).add(key));
      }
      if (resolve) await onResolve(findings.map((f) => f.id));
      toast.show({ title: `${count(subjects, "subjects")} blocked`, description: "The SDKs pick it up within a minute.", tone: "ok" });
      onClose(true);
    });
  const close = () => !act.busy && onClose(done.size > 0);
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && close()}
      title={`Block ${count(subjects, "subjects")}?`}
      description="Blocks the IPs and accounts of the selected findings in the projects they were seen in. Audited, and each block can be revoked at any time."
      footer={
        <>
          <Button variant="ghost" onClick={close} disabled={act.busy}>
            Cancel
          </Button>
          <Button variant="primary" tone="danger" onClick={() => void submit()} loading={act.busy}>
            {resolve ? "Block and resolve" : "Block"}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {act.error && <Alert tone="danger">{`${done.size} of ${targets.size} blocks were created, try again to continue: ${act.error.message}`}</Alert>}
        {skipped > 0 && <p className="m-0 text-sm text-ink-2">{count(skipped, "selected findings")} cannot be blocked (IP not stored, or no permission) and will not be changed.</p>}
        <Field label="Duration">
          <Select value={minutes} onValueChange={setMinutes} items={DURATIONS} />
        </Field>
        <Checkbox label="Resolve the findings afterwards" checked={resolve} onCheckedChange={setResolve} />
      </div>
    </Dialog>
  );
}

export function FindingPage() {
  const s = useSecurity();
  const { id = "" } = useParams();
  const toast = useToast();
  const res = useApi<FindingDetail>(s.entityApi(`/findings/${encodeURIComponent(id)}`));
  const [busy, setBusy] = useState("");
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  const crumbs = [{ label: "Findings", href: s.href("/findings") }, { label: res.data?.finding.shortId ?? "Finding" }];
  const d = res.data;
  if (!d)
    return (
      <DetailFallback
        res={res}
        header={<PageHeader icon={<ShieldAlert />} title="Finding" breadcrumbs={crumbs} />}
        what="finding"
        description="It may belong to a project you cannot see."
        back={{ label: "Back to findings", href: s.href("/findings") }}
      />
    );
  const f = d.finding;
  const patch = async (key: string, body: { status?: FindingStatus; assignee?: string }) => {
    setBusy(key);
    try {
      await api(s.entityApi(`/findings/${f.id}`), { method: "PATCH", body });
      res.reload();
    } catch (e) {
      toast.show({ title: "Could not update the finding", description: (e as Error).message, tone: "danger" });
    } finally {
      setBusy("");
    }
  };
  // Per project: in an unfiltered view the user may hold these in some projects only.
  const triage = s.canIn(f.project, "security.findings.manage");
  const ipKnown = f.subjectKind === "ip" && f.ip;
  const minutes = f.details.windowSeconds;
  const value = f.subjectKind === "ip" ? f.ip : f.subject;
  const kind = f.subjectKind === "ip" ? "ip" : "account";
  const target: { kind: ActionDraft["kind"]; value: string } = kind === "ip" ? ipTarget(value) : { kind, value };
  const projects = s.projectsWith("security.actions.manage", [f.project, ...f.projects.filter((p) => p !== f.project)].filter(Boolean));
  const act = projects.length > 0;
  const status = (st: FindingStatus, label: string) =>
    f.status !== st && (
      <Button size="sm" loading={busy === st} onClick={() => void patch(st, { status: st })}>
        {label}
      </Button>
    );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<ShieldAlert />}
        title={f.title}
        breadcrumbs={crumbs}
        actions={
          <div className="flex flex-wrap gap-2">
            <AiActions org={s.org.slug} prompt="analyze" target={`finding:${f.id}`} alternate />
            <CopyForAI
              getText={async () => {
                const comments = await api<{ comments: Comment[] }>(s.entityApi(`/findings/${f.id}/comments`)).then((c) => c.comments, () => undefined);
                return findingMarkdown(f, d.evidence, d.actions, { rule: d.rule, policy: d.policy, comments, response: responseText(f, d) });
              }}
            />
          </div>
        }
      />
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-3">
        <Panel title="Details" className="order-1 xl:order-none xl:col-span-2">
          <KeyValueList
            className="[overflow-wrap:anywhere]"
            items={[
              { key: "Severity", value: <Link to={s.href("/findings", { severity: f.severity, status: "all" })} title={`${f.severity} findings`}><SeverityBadge severity={f.severity} /></Link> },
              { key: "Status", value: <Link to={s.href("/findings", { status: f.status })} title="Findings with this status"><StatusBadge status={f.status} /></Link> },
              { key: f.subjectKind === "ip" ? "IP" : "Account", value: subject(s, f) },
              {
                key: "Rule",
                value: (
                  <span className="flex flex-col">
                    <FilterLink to={s.href("/findings", { rule: f.rule, status: "all" })}>{d.rule?.title || f.rule}</FilterLink>
                    {d.rule?.description && <span className="text-sm text-ink-2">{d.rule.description}</span>}
                  </span>
                ),
              },
              {
                key: "Response",
                value: (
                  <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                    <Link to={s.href("/findings", { response: f.response, status: "all" })} title="Findings with this response">
                      <ResponseBadge response={f.response} />
                    </Link>
                    <span>{responseText(f, d)}</span>
                  </span>
                ),
              },
              ...(d.policy ? [{ key: "Rule action now", value: <ModeNote s={s} enforce={0} of={1} project={f.project} action={d.policy.action} /> }] : []),
              ...(f.details.measured !== undefined
                ? [{ key: "Measured", value: `${count(f.details.measured, f.details.unit ?? "")} (limit ${fmt(f.details.limit ?? 0)} in ${fmtSeconds(minutes ?? 0)})` }]
                : []),
              ...(f.details.wouldBlock
                ? [{ key: "Would have blocked", value: `${f.details.wouldBlock.kind === "account" ? "The account" : f.details.wouldBlock.kind === "cidr" ? `The network ${f.details.wouldBlock.value}` : `The IP ${f.details.wouldBlock.value}`} for ${fmtSeconds(f.details.wouldBlock.seconds)} with the rule “${d.rule?.title || f.rule}” on Block` }]
                : []),
              { key: "Events", value: <FilterLink to={s.href(f.subjectKind === "ip" ? `/ips/${encodeURIComponent(f.ip || f.subject)}` : `/accounts/${encodeURIComponent(f.subject)}`)}>{fmt(f.eventCount)}</FilterLink> },
              {
                key: "Projects",
                value: (
                  <span className="flex flex-wrap gap-x-2">
                    {(f.projects.length ? f.projects : [f.project]).map((p) => (
                      <FilterLink key={p} to={s.href("/findings", { project: p, status: "all" })}>
                        {p}
                      </FilterLink>
                    ))}
                  </span>
                ),
              },
              ...(f.country ? [{ key: "Country", value: countryName(f.country) }] : []),
              { key: "First seen", value: <RelativeTime date={f.firstSeen} /> },
              { key: "Last seen", value: <RelativeTime date={f.lastSeen} /> },
              { key: "Assignee", value: personName(f.assignee) },
              { key: "Finding ID", value: <Copyable value={f.shortId} what="finding ID" mono /> },
            ]}
          />
        </Panel>
        {/* one column: triage and respond, details, comments (the column is display: contents) */}
        <div className="contents xl:flex xl:flex-col xl:gap-6">
          {triage && (
            <Panel icon={<ListChecks />} title="Triage" description="Dismiss: real, but no action needed. False positive: the detection was wrong. Both keep the rule quiet for this subject for 24 hours, resolved findings for 30 minutes.">
              <div className="flex flex-wrap gap-2">
                {status("acknowledged", "Acknowledge")}
                {status("resolved", "Resolve")}
                {status("dismissed", "Dismiss")}
                {status("false_positive", "False positive")}
                {f.status !== "auto_handled" && status("open", "Reopen")}
                <Button size="sm" variant="ghost" loading={busy === "me"} onClick={() => void patch("me", { assignee: "me" })}>
                  Assign to me
                </Button>
                {f.assignee && (
                  <Button size="sm" variant="ghost" loading={busy === "un"} onClick={() => void patch("un", { assignee: "" })}>
                    Unassign
                  </Button>
                )}
              </div>
            </Panel>
          )}
          {act && (
            <Panel icon={<Ban />} title="Respond" description="Temporary and revocable. The SDKs apply blocks within a minute; a lock is only recorded for your team.">
              <div className="flex flex-wrap gap-2">
                {(f.subjectKind === "account" || ipKnown) && (
                  <Button size="sm" variant="primary" tone="danger" onClick={() => setDraft({ type: "block", ...target, findingId: f.id, reason: f.title })}>
                    Block {kind === "ip" ? "IP" : "account"}
                  </Button>
                )}
                {f.subjectKind === "account" && (
                  <>
                    <Button size="sm" onClick={() => setDraft({ type: "step_up", kind: "account", value, findingId: f.id, reason: f.title })}>
                      Require new sign-in
                    </Button>
                    <Button size="sm" onClick={() => setDraft({ type: "lock_suggested", kind: "account", value, findingId: f.id, reason: f.title })}>
                      Suggest lock
                    </Button>
                  </>
                )}
                {(f.subjectKind === "account" || ipKnown) && (
                  <Button size="sm" onClick={() => setDraft({ type: "clear", kind, value, findingId: f.id, reason: f.title })}>
                    Lift local blocks
                  </Button>
                )}
                {(f.subjectKind === "account" || ipKnown) && (
                  <Button size="sm" variant="ghost" onClick={() => setDraft({ type: "allow", ...target, findingId: f.id, reason: "False positive: " + f.title })}>
                    Allow
                  </Button>
                )}
              </div>
            </Panel>
          )}
          <div className="order-2 min-w-0 xl:order-none">
            <CommentsPanel path={s.entityApi(`/findings/${f.id}/comments`)} canWrite={triage} canModerate={s.canIn(f.project, "security.settings.manage")} />
          </div>
        </div>
      </div>
      {d.actions.length > 0 && (
        <DataTable label="Actions on this finding" icon={<Ban />} title="Actions" rows={d.actions} columns={actionColumns(s, res.reload)} getRowId={(a) => a.id} pageSize={1000} />
      )}
      <Panel flush title={`Evidence (${count(d.evidence.length, "events")})`} description="Snapshots of the matching events, kept with the finding.">
        {d.evidence.length === 0 ? <p className="m-0 p-4 text-sm text-ink-2">No evidence kept.</p> : <EventList s={s} events={d.evidence} label="Evidence" ai={false} />}
      </Panel>
      <p className="m-0 text-sm">
        <Link className="text-accent-text hover:underline" to={s.href("/events", { [f.subjectKind === "ip" ? "ip" : "account"]: f.subjectKind === "ip" ? f.ip || f.subject : f.subject, range: "7d" })}>
          All events of this {f.subjectKind === "ip" ? "IP" : "account"} in the last 7 days
        </Link>
      </p>
      {draft && (
        <ActionDialog
          s={s}
          projects={projects}
          draft={draft}
          onClose={() => setDraft(null)}
          onDone={() => {
            setDraft(null);
            res.reload();
          }}
        />
      )}
    </div>
  );
}
