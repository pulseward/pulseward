import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { Ban, ListChecks, ShieldAlert, TriangleAlert } from "lucide-react";
import { Button } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { MultiSelect, Select } from "@a31labs/rax/select";
import { useToast } from "@a31labs/rax/toast";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api } from "@/kernel/api";
import { DetailFallback } from "@/kernel/data";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { FixWithAI } from "@/kernel/fix-with-ai";
import { Copyable } from "@/kernel/copy";
import { findingMarkdown, findingsMarkdown } from "./ai";
import { ActionDialog, actionColumns, type ActionDraft } from "./actions";
import { EventList } from "./events";
import { AccountLink, capitalize, countryName, FilterLink, fmt, fmtSeconds, IpLink, LoadMore, personName, SeverityBadge, severityRank, STATUS_LABEL, StatusBadge, type Sec, useApi, useCursorList, useParam, useSecurity } from "./lib";
import type { Action, Finding, FindingStatus, SecurityEvent } from "./types";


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
          <span className="truncate text-sm font-normal text-ink-2" title={`${f.projects.join(", ") || f.project} · ${f.rule}`}>
            {f.projects.join(", ") || f.project} · {f.rule}
          </span>
          {/* The Subject column is hidden below md: show the attacked IP or account here instead. */}
          <span className="truncate text-sm font-normal md:hidden">{subject(s, f)}</span>
        </span>
      ),
      sortValue: (f) => f.title,
    },
    { id: "severity", header: "Severity", cell: (f) => <SeverityBadge severity={f.severity} />, sortValue: (f) => severityRank(f.severity), firstSort: "desc", hideable: true },
    { id: "subject", hideBelow: "md", header: "Subject", cell: (f) => subject(s, f), sortValue: (f) => (f.subjectKind === "ip" ? f.ip || f.subject : f.subject), hideable: true },
    { id: "status", hideBelow: "sm", header: "Status", cell: (f) => <StatusBadge status={f.status} />, sortValue: (f) => STATUS_LABEL[f.status], hideable: true },
    { id: "events", hideBelow: "sm", header: "Events", numeric: true, cell: (f) => fmt(f.eventCount), sortValue: (f) => f.eventCount, firstSort: "desc", hideable: true },
    { id: "last", hideBelow: "sm", header: "Last seen", cell: (f) => <RelativeTime date={f.lastSeen} />, sortValue: (f) => f.lastSeen, firstSort: "desc", hideable: true },
  ];
}

const RULES = ["brute_force_ip", "brute_force_account", "credential_stuffing", "distributed_attack", "multi_app", "impossible_travel", "new_country", "api_hammering", "probing", "scanner", "enumeration", "signup_flood", "reset_flood", "account_takeover", "compromise_after_attack", "token_reuse", "bulk_export", "webhook_forgery", "admin_burst", "sensitive_admin_action", "sdk_detection"];

export function FindingsPage() {
  const s = useSecurity();
  const navigate = useNavigate();
  const { params, set } = useParam();
  // ponytail: "active" (the default and older links) means open + acknowledged, "all" means no filter.
  const status = params.get("status") ?? "active";
  const statuses = (status === "active" ? "open,acknowledged" : status === "all" ? "" : status).split(",").filter(Boolean) as FindingStatus[];
  const severity = params.get("severity") ?? "";
  const rule = params.get("rule") ?? "";
  const assignee = params.get("assignee") ?? "";
  const list = useCursorList<Finding>(s.api("/findings", { status, severity, rule, assignee, ip: params.get("ip"), account: params.get("account") }), "findings");
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<TriangleAlert />}
        title="Findings"
        actions={<CopyForAI getText={() => findingsMarkdown(list.rows, { scope: s.scopeName, filters: { status, severity, rule, assignee, ip: params.get("ip") ?? "", account: params.get("account") ?? "" } })} />}
      />
      {/* On phones the filters pair up: half the row minus half of FilterBar's 12px gap. */}
      <FilterBar
        query={params.get("ip") ?? params.get("account") ?? ""}
        onQueryChange={(v) => {
          const q = v.trim();
          const ip = /^[0-9.]+$|:/.test(q);
          set({ ip: ip && q ? q : null, account: !ip && q ? q : null }, true); // typing replaces the history entry
        }}
        placeholder="IP, user ID, email or email hash"
      >
        <MultiSelect
          aria-label="Status"
          className="w-[calc(50%-6px)] sm:w-48"
          value={statuses}
          onValueChange={(v) => set({ status: v.length ? v.join(",") : "all" })}
          placeholder="All statuses"
          items={(Object.keys(STATUS_LABEL) as FindingStatus[]).map((k) => ({ value: k, label: STATUS_LABEL[k] }))}
        />
        <Select
          aria-label="Severity"
          className="w-[calc(50%-6px)] sm:w-40"
          value={severity}
          onValueChange={(v) => set({ severity: v || null })}
          items={[{ value: "", label: "All severities" }, ...["critical", "high", "medium", "low"].map((v) => ({ value: v, label: capitalize(v) }))]}
        />
        <Select aria-label="Rule" className="w-[calc(50%-6px)] sm:w-48" value={rule} onValueChange={(v) => set({ rule: v || null })} items={[{ value: "", label: "All rules" }, ...RULES.map((r) => ({ value: r, label: capitalize(r) }))]} />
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
      </FilterBar>
      <DataTable
        label="Findings"
        rows={list.rows}
        columns={findingColumns(s)}
        getRowId={(f) => f.id}
        state={list.state}
        error={list.error?.message}
        onRetry={list.reload}
        pageSize={1000}
        rowHref={(f) => s.href(`/findings/${f.id}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No findings", description: "Nothing matches. Detections across your apps appear here." }}
      />
      <LoadMore list={list} />
    </div>
  );
}

type Detail = { finding: Finding; evidence: SecurityEvent[]; actions: Action[] };

export function FindingPage() {
  const s = useSecurity();
  const { id = "" } = useParams();
  const toast = useToast();
  const res = useApi<Detail>(s.entityApi(`/findings/${encodeURIComponent(id)}`));
  const [busy, setBusy] = useState("");
  const [draft, setDraft] = useState<ActionDraft | null>(null);
  const crumbs = [{ label: "Findings", href: s.href("/findings") }, { label: res.data?.finding.title ?? "Finding" }];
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
            <FixWithAI org={s.org.slug} target={`finding:${f.id}`} />
            <CopyForAI getText={() => findingMarkdown(f, d.evidence, d.actions)} />
          </div>
        }
      />
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-3">
        <Panel title="Details" className="xl:col-span-2">
          <KeyValueList
            className="break-all"
            items={[
              { key: "Severity", value: <Link to={s.href("/findings", { severity: f.severity, status: "all" })} title={`${f.severity} findings`}><SeverityBadge severity={f.severity} /></Link> },
              { key: "Status", value: <Link to={s.href("/findings", { status: f.status })} title="Findings with this status"><StatusBadge status={f.status} /></Link> },
              { key: f.subjectKind === "ip" ? "IP" : "Account", value: subject(s, f) },
              { key: "Rule", value: <FilterLink to={s.href("/findings", { rule: f.rule, status: "all" })}>{f.rule}</FilterLink> },
              ...(f.details.measured !== undefined
                ? [{ key: "Measured", value: `${fmt(f.details.measured)} ${f.details.unit ?? ""} (limit ${fmt(f.details.limit ?? 0)} in ${fmtSeconds(minutes ?? 0)})` }]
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
              { key: "Finding ID", value: <Copyable value={f.id} what="finding ID" mono /> },
            ]}
          />
        </Panel>
        <div className="flex flex-col gap-6">
          {triage && (
            <Panel icon={<ListChecks />} title="Triage" description="Resolved findings stay quiet for 30 minutes, false positives for 24 hours.">
              <div className="flex flex-wrap gap-2">
                {status("acknowledged", "Acknowledge")}
                {status("resolved", "Resolve")}
                {status("false_positive", "False positive")}
                {status("open", "Reopen")}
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
                  <Button size="sm" variant="primary" tone="danger" onClick={() => setDraft({ type: "block", kind, value, findingId: f.id, reason: f.title })}>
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
                <Button size="sm" variant="ghost" onClick={() => setDraft({ type: "allow", kind, value, findingId: f.id, reason: "False positive: " + f.title })}>
                  Allow
                </Button>
              </div>
            </Panel>
          )}
        </div>
      </div>
      {d.actions.length > 0 && (
        <DataTable label="Actions on this finding" icon={<Ban />} title="Actions" rows={d.actions} columns={actionColumns(s, res.reload)} getRowId={(a) => a.id} pageSize={1000} />
      )}
      <Panel flush title={`Evidence (${d.evidence.length} events)`} description="Snapshots of the matching events, kept with the finding.">
        {d.evidence.length === 0 ? <p className="m-0 p-4 text-sm text-ink-2">No evidence kept.</p> : <EventList s={s} events={d.evidence} label="Evidence" />}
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
