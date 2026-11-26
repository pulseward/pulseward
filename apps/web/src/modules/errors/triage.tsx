import { useState } from "react";
import { ChevronDown } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Menu } from "@a31labs/rax/menu";
import { Select } from "@a31labs/rax/select";
import { SelectionBar } from "@a31labs/rax/selection-bar";
import { api, orgPath } from "@/kernel/api";
import { personName } from "@/kernel/format";
import { useAction } from "@/kernel/data";
import { useApi, useErrors } from "./lib";
import type { Issue, IssueStatus, Person, StatusDetails } from "./types";

/** A status with its optional Sentry qualifier (PATCH body). */
export type StatusChange = { status: IssueStatus; statusDetails?: StatusDetails };

type Option = [label: string, details?: StatusDetails, description?: string];
// Release resolutions reopen only on a newer release's events from an environment the issue had
// been seen in, so a preview deployment's release does not reopen a production issue.
const releaseHint = "Reopens on events of a newer release, only from environments the issue was seen in";
const resolveOptions: Option[] = [
  ["Resolve", undefined, "Reopens on its next event"],
  ["Resolve in next release", { inNextRelease: true }, releaseHint],
  ["Resolve in current release", { inRelease: "latest" }, releaseHint],
];
const ignoreOptions: Option[] = [
  ["Ignore forever"],
  ["Ignore until escalating", { ignoreUntilEscalating: true }],
  ["Ignore for 30 minutes", { ignoreDuration: 30 }],
  ["Ignore for 2 hours", { ignoreDuration: 120 }],
  ["Ignore for 24 hours", { ignoreDuration: 1440 }],
  ["Ignore for 1 week", { ignoreDuration: 10080 }],
  ["Ignore until 10 more events", { ignoreCount: 10 }],
  ["Ignore until 100 more events", { ignoreCount: 100 }],
  ["Ignore until 1,000 more events", { ignoreCount: 1000 }],
  ["Ignore until 10 more users", { ignoreUserCount: 10 }],
  ["Ignore until 100 more users", { ignoreUserCount: 100 }],
];

/** The Resolve and Ignore menus with Sentry's variants; `busy` is the status being set. */
export function StatusMenus({ onChange, busy, size }: { onChange: (c: StatusChange) => void; busy: string | null; size?: "sm" }) {
  const menu = (status: IssueStatus, label: string, options: Option[]) => (
    <Menu
      items={options.map(([l, d, description]) => ({ label: l, description, onSelect: () => onChange(d ? { status, statusDetails: d } : { status }) }))}
      trigger={
        <Button size={size} loading={busy === status} disabled={busy !== null && busy !== status}>
          {label}
          <ChevronDown aria-hidden size={16} />
        </Button>
      }
    />
  );
  return (
    <>
      {menu("resolved", "Resolve", resolveOptions)}
      {menu("ignored", "Ignore", ignoreOptions)}
    </>
  );
}

export { detailsText } from "./ai";

/**
 * The members who can be assigned. The org member list needs tenancy.members.view; without it the
 * choice is "me" and the current assignee. The server checks that the assignee can see the project.
 */
function useAssignees(current: Person | null) {
  const e = useErrors();
  const res = useApi<{ members: { userId: string; name: string; email: string }[] }>(e.can("tenancy.members.view") ? `${orgPath(e.org.slug)}/members` : null);
  const items = [
    { value: "", label: "Unassigned" },
    { value: "me", label: "Assign to me" },
    ...(res.data?.members ?? []).map((m) => ({ value: m.userId, label: m.name || m.email })),
  ];
  if (current && !items.some((i) => i.value === current.id)) items.push({ value: current.id, label: personName(current) });
  return items;
}

/** The issue's assignee: a select for people who may triage, else the name. */
export function AssigneeSelect({ issue, issueId, onChanged }: { issue: Issue; issueId: string; onChanged: () => void }) {
  const e = useErrors();
  const items = useAssignees(issue.assignee);
  const act = useAction();
  if (!e.canIn(issue.project, "errors.issues.manage")) return <span>{issue.assignee ? personName(issue.assignee) : "Unassigned"}</span>;
  const change = (v: string) =>
    act.run(async () => {
      await api(e.issueApi(issueId), { method: "PATCH", body: { assignee: v } });
      onChanged();
    });
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Select aria-label="Assignee" className="w-full" value={issue.assignee?.id ?? ""} onValueChange={(v) => void change(v)} items={items} disabled={act.busy} />
      {act.error && <Alert tone="danger">{act.error.message}</Alert>}
    </div>
  );
}

/** Bulk actions on the selected issues of the list: status, assign to me, unassign, delete. */
export function BulkActions({ selected, onClear, onDone }: { selected: Set<string>; onClear: () => void; onDone: () => void }) {
  const e = useErrors();
  const act = useAction();
  const busy = act.running;
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [confirmMerge, setConfirmMerge] = useState(false);
  const issues = [...selected]; // short IDs
  // Merging needs issues of one project.
  const oneProject = new Set(issues.map((i) => i.slice(0, i.lastIndexOf("-")))).size === 1;
  const run = (key: string, call: () => Promise<unknown>) =>
    act.run(async () => {
      await call();
      onClear();
      onDone();
    }, key);
  const patch = (key: string, body: Partial<StatusChange> & { assignee?: string }) =>
    run(key, () => api(e.api("/issues"), { method: "PATCH", body: { issues, ...body } }));
  const button = (key: string, label: string, body: { status?: IssueStatus; assignee?: string }) => (
    <Button size="sm" onClick={() => void patch(key, body)} loading={busy === key} disabled={busy !== null && busy !== key}>
      {label}
    </Button>
  );
  if (!e.can("errors.issues.manage")) return null;
  return (
    <>
      <SelectionBar count={selected.size} onClear={onClear} label="issues selected" sticky>
        <StatusMenus size="sm" busy={busy} onChange={(c) => void patch(c.status, c)} />
        {button("reopen", "Reopen", { status: "unresolved" })}
        {button("me", "Assign to me", { assignee: "me" })}
        {button("unassign", "Unassign", { assignee: "" })}
        {selected.size >= 2 && oneProject && (
          <Button size="sm" onClick={() => setConfirmMerge(true)} disabled={busy !== null}>
            Merge
          </Button>
        )}
        {e.can("errors.settings.manage") && (
          <Button size="sm" variant="danger" onClick={() => setConfirmDelete(true)} disabled={busy !== null}>
            Delete
          </Button>
        )}
      </SelectionBar>
      {act.error && <Alert tone="danger">{act.error.message}</Alert>}
      <ConfirmDialog
        open={confirmMerge}
        onOpenChange={setConfirmMerge}
        title={`Merge ${selected.size} issues?`}
        description="The issue with the most events keeps its short ID and status and takes over the events, users and comments of the others, which are removed. New events of the merged issues arrive in it. This cannot be undone."
        confirmLabel="Merge issues"
        onConfirm={() => run("merge", () => api(e.api("/issues/merge"), { method: "POST", body: { issues } }))}
      />
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={`Delete ${selected.size} ${selected.size === 1 ? "issue" : "issues"}?`}
        description="The issues and all their events are deleted for good. New events with the same fingerprint open new issues."
        confirmLabel="Delete issues"
        onConfirm={() => run("delete", () => api(e.api("/issues", { issues: issues.join(",") }), { method: "DELETE" }))}
      />
    </>
  );
}
