import { useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Select } from "@a31labs/rax/select";
import { SelectionBar } from "@a31labs/rax/selection-bar";
import { api, orgPath } from "@/kernel/api";
import { useApi, useErrors } from "./lib";
import type { Issue, IssueStatus, Person } from "./types";

const NONE = "-";

/** A person's display name; people who lost access show as "Former member". */
export const personName = (p: Person) => (p.former ? "Former member" : p.name || p.id);

/**
 * The members who can be assigned. The org member list needs tenancy.members.view; without it the
 * choice is "me" and the current assignee. The server checks that the assignee can see the project.
 */
function useAssignees(current: Person | null) {
  const e = useErrors();
  const res = useApi<{ members: { userId: string; name: string; email: string }[] }>(e.can("tenancy.members.view") ? `${orgPath(e.org.slug)}/members` : null);
  const items = [
    { value: NONE, label: "Unassigned" },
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
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  if (!e.canIn(issue.project, "errors.issues.manage")) return <span>{issue.assignee ? personName(issue.assignee) : "Unassigned"}</span>;
  const change = async (v: string) => {
    setBusy(true);
    setError(undefined);
    try {
      await api(e.issueApi(issueId), { method: "PATCH", body: { assignee: v === NONE ? "" : v } });
      onChanged();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Select aria-label="Assignee" className="w-full" value={issue.assignee?.id ?? NONE} onValueChange={(v) => void change(v)} items={items} disabled={busy} />
      {error && <Alert tone="danger">{error}</Alert>}
    </div>
  );
}

/** Bulk actions on the selected issues of the list: status, assign to me, unassign, delete. */
export function BulkActions({ selected, onClear, onDone }: { selected: Set<string>; onClear: () => void; onDone: () => void }) {
  const e = useErrors();
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string>();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [confirmMerge, setConfirmMerge] = useState(false);
  const issues = [...selected]; // short IDs
  // Merging needs issues of one project.
  const oneProject = new Set(issues.map((i) => i.slice(0, i.lastIndexOf("-")))).size === 1;
  const run = async (key: string, call: () => Promise<unknown>) => {
    setBusy(key);
    setError(undefined);
    try {
      await call();
      onClear();
      onDone();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(null);
    }
  };
  const patch = (key: string, body: { status?: IssueStatus; assignee?: string }) =>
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
        {button("resolve", "Resolve", { status: "resolved" })}
        {button("ignore", "Ignore", { status: "ignored" })}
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
      {error && <Alert tone="danger">{error}</Alert>}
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
