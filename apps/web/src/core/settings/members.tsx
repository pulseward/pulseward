// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { textLink } from "@/kernel/entity-link";
import { UserPlus } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { Copyable } from "@/kernel/copy";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { Skeleton } from "@a31labs/rax/skeleton";
import { Textarea } from "@a31labs/rax/textarea";
import { ApiError, api, orgPath } from "@/kernel/api";
import { useSession, useTenant, type Role } from "@/kernel/context";
import {
  ErrorAlert,
  assignableRoles,
  ROLES,
  roleHas,
  roleLabel,
  useAction,
  useApi,
  type Catalog,
  type Grant,
  type Invitation,
  type Member,
  type Project,
} from "./lib";

export function MembersPage() {
  const { org, can, refresh } = useTenant();
  const { user } = useSession();
  const navigate = useNavigate();
  const [params, setParams] = useSearchParams();
  const base = orgPath(org.slug);
  const members = useApi<{ members: Member[] }>(`${base}/members`);
  const without2FA = params.get("twofactor") === "off";
  const owners = members.data?.members.filter((m) => m.role === "owner").length ?? 0;
  const canManage = can("tenancy.members.manage");
  const [inviting, setInviting] = useState(false);
  const [granting, setGranting] = useState<Member | null>(null);
  const [removing, setRemoving] = useState<Member | null>(null);
  const [leaving, setLeaving] = useState(false);
  const act = useAction();
  const roles = assignableRoles(org.role);

  const changeRole = (m: Member, role: Role) =>
    act.run(async () => {
      await api(`${base}/members/${m.userId}`, { method: "PATCH", body: { role } });
      members.reload();
      if (m.userId === user?.id) refresh(); // stepped down: fewer permissions now
    });
  // Owners may step down while another owner remains; everyone else's own role is fixed.
  const canEditRole = (m: Member) =>
    canManage && roles.some((r) => r.value === m.role) && (m.userId !== user?.id || (m.role === "owner" && owners > 1));

  const columns: Column<Member>[] = [
    {
      id: "name",
      header: "Member",
      cell: (m) => (m.userId === user?.id ? `${m.name} (you)` : m.name),
      sortValue: (m) => m.name,
    },
    { id: "email", header: "Email", cell: (m) => <Copyable value={m.email} what="email" />, sortValue: (m) => m.email, hideable: true },
    ...(can("audit.log.view")
      ? [{ id: "activity", header: "Activity", hideable: true, cell: (m: Member) => <Link to={`/${org.slug}/settings/audit?actor=${encodeURIComponent(m.userId)}`} className={textLink} aria-label={`Audit log of ${m.name || m.email}`}>Audit log</Link> }]
      : []),
    {
      id: "role",
      header: "Role",
      sortValue: (m) => ROLES.indexOf(m.role),
      hideable: true,
      cell: (m) =>
        canEditRole(m) ? (
          <Select aria-label={`Role of ${m.name}`} value={m.role} items={roles} onValueChange={(r) => void changeRole(m, r)} />
        ) : (
          <Badge>{roleLabel(m.role)}</Badge>
        ),
    },
    {
      id: "2fa",
      header: "Two-factor",
      cell: (m) => (m.twoFactorEnabled ? <Badge tone="ok">Enabled</Badge> : <Badge tone="idle">Off</Badge>),
      sortValue: (m) => (m.twoFactorEnabled ? 1 : 0),
      hideable: true,
    },
    { id: "joined", header: "Joined", cell: (m) => <RelativeTime date={m.joinedAt} />, sortValue: (m) => m.joinedAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (m) => (
        <div className="flex justify-end gap-2">
          {canManage && m.userId !== user?.id && m.role !== "owner" && (
            <Button size="sm" variant="ghost" onClick={() => setGranting(m)}>
              Permissions
            </Button>
          )}
          {m.userId === user?.id ? (
            <Button size="sm" variant="ghost" onClick={() => setLeaving(true)}>
              Leave
            </Button>
          ) : (
            canManage &&
            roles.some((r) => r.value === m.role) && (
              <Button size="sm" variant="ghost" onClick={() => setRemoving(m)}>
                Remove
              </Button>
            )
          )}
        </div>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <ErrorAlert message={act.message} />
      <DataTable
        label="Members"
        title="Members"
        rows={(members.data?.members ?? []).filter((m) => !without2FA || !m.twoFactorEnabled)}
        columns={columns}
        getRowId={(m) => m.userId}
        toolbar={
          without2FA && (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-ink-2">Showing members without two-factor authentication.</span>
              <Button size="sm" variant="ghost" onClick={() => setParams({}, { replace: true })}>
                Show all
              </Button>
            </div>
          )
        }
        state={members.state}
        error={members.error?.message}
        onRetry={members.reload}
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setInviting(true)}>
              <UserPlus aria-hidden size={16} /> Invite member
            </Button>
          )
        }
      />
      {canManage && <Invitations key={String(inviting)} onInvite={() => setInviting(true)} />}
      {inviting && <InviteDialog onClose={() => setInviting(false)} />}
      {granting && <GrantsDialog member={granting} onClose={() => setGranting(null)} />}
      <ConfirmDialog
        open={removing !== null}
        onOpenChange={(o) => !o && setRemoving(null)}
        title={`Remove ${removing?.name ?? "member"}?`}
        description="They lose access to every project of this organization, and their individual permissions are deleted."
        confirmLabel="Remove member"
        onConfirm={async () => {
          if (!removing) return;
          await api(`${base}/members/${removing.userId}`, { method: "DELETE" });
          setRemoving(null);
          members.reload();
        }}
      />
      <ConfirmDialog
        open={leaving}
        onOpenChange={setLeaving}
        title={`Leave ${org.name}?`}
        description="You lose access to every project of this organization until someone invites you again."
        confirmLabel="Leave organization"
        onConfirm={async () => {
          await api(`${base}/membership`, { method: "DELETE" });
          navigate("/");
        }}
      />
    </div>
  );
}

function Invitations({ onInvite }: { onInvite: () => void }) {
  const { org } = useTenant();
  const base = orgPath(org.slug);
  const res = useApi<{ invitations: Invitation[]; mailEnabled?: boolean }>(`${base}/invitations`);
  const [revoking, setRevoking] = useState<Invitation | null>(null);
  const [resent, setResent] = useState<InviteResult | null>(null);
  const resender = useAction();
  const resend = (i: Invitation) =>
    void resender.run(async () => {
      const r = await api<{ token: string; emailed: boolean }>(`${base}/invitations/${i.id}/resend`, { method: "POST" });
      setResent({ email: i.email, link: `${window.location.origin}/invite/${r.token}`, emailed: r.emailed });
      res.reload();
    }, i.id);
  const columns: Column<Invitation>[] = [
    { id: "email", header: "Email", cell: (i) => <Copyable value={i.email} what="email" />, sortValue: (i) => i.email },
    { id: "role", header: "Role", cell: (i) => <Badge>{roleLabel(i.role)}</Badge>, sortValue: (i) => ROLES.indexOf(i.role), hideable: true },
    { id: "expires", header: "Expires", cell: (i) => <RelativeTime date={i.expiresAt} />, sortValue: (i) => i.expiresAt, hideable: true },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (i) => (
        <div className="flex justify-end gap-2">
          {res.data?.mailEnabled && (
            <Button size="sm" variant="ghost" onClick={() => resend(i)} loading={resender.running === i.id} disabled={resender.busy}>
              Resend
            </Button>
          )}
          <Button size="sm" variant="ghost" onClick={() => setRevoking(i)}>
            Revoke
          </Button>
        </div>
      ),
    },
  ];
  return (
    <>
      <ErrorAlert message={resender.message} />
      <DataTable
        label="Pending invitations"
        title="Pending invitations"
        rows={res.data?.invitations ?? []}
        columns={columns}
        getRowId={(i) => i.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        empty={{ title: "No pending invitations", action: <Button onClick={onInvite}>Invite member</Button> }}
      />
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(o) => !o && setRevoking(null)}
        title={`Revoke the invitation for ${revoking?.email ?? ""}?`}
        description="The invitation link stops working."
        confirmLabel="Revoke invitation"
        onConfirm={async () => {
          if (!revoking) return;
          await api(`${base}/invitations/${revoking.id}`, { method: "DELETE" });
          setRevoking(null);
          res.reload();
        }}
      />
      <Dialog
        open={resent !== null}
        onOpenChange={(o) => !o && setResent(null)}
        title={`Invitation for ${resent?.email ?? ""} renewed`}
        description="The new link is valid for 7 days. The previous link no longer works."
        footer={
          <Button variant="primary" onClick={() => setResent(null)}>
            Done
          </Button>
        }
      >
        {resent && <InviteResults results={[resent]} />}
      </Dialog>
    </>
  );
}

/** Splits pasted addresses (lines, commas, semicolons, spaces), deduplicated case-insensitively. */
export function parseEmails(text: string): string[] {
  const seen = new Set<string>();
  return text
    .split(/[\s,;]+/)
    .map((e) => e.trim())
    .filter((e) => e && !seen.has(e.toLowerCase()) && seen.add(e.toLowerCase()));
}

const MAX_INVITES = 50;
type InviteResult = { email: string; link?: string; emailed?: boolean; error?: string };

/** The outcome per address: emailed or not, failures, and each link (shown only once). */
function InviteResults({ results }: { results: InviteResult[] }) {
  const ok = results.filter((r) => r.link);
  const failed = results.filter((r) => r.error);
  const emailed = ok.filter((r) => r.emailed);
  return (
    <div className="flex flex-col gap-5">
      {ok.length > 0 && emailed.length === ok.length && (
        <Alert tone="ok">{ok.length === 1 ? "Invitation email sent." : `${ok.length} invitation emails sent.`} You can also pass on the links below; they are shown only once.</Alert>
      )}
      {ok.length > 0 && emailed.length < ok.length && (
        <Alert tone="ok">
          {emailed.length > 0 ? `${emailed.length} of ${ok.length} invitations were emailed. ` : ""}Send {emailed.length > 0 ? "the others" : "each person"} their link. Links are
          shown only once.
        </Alert>
      )}
      {failed.length > 0 && (
        <Alert tone="danger" title={`${failed.length} not invited`}>
          <ul>
            {failed.map((r) => (
              <li key={r.email}>
                {r.email}: {r.error}
              </li>
            ))}
          </ul>
        </Alert>
      )}
      {ok.map((r) => (
        <CopyField key={r.email} showLabel label={r.emailed ? `${r.email} (emailed)` : r.email} value={r.link!} />
      ))}
    </div>
  );
}

/** Invites one or many addresses with one role; emails each link when the instance has email, and shows each link once. */
function InviteDialog({ onClose }: { onClose: () => void }) {
  const { org } = useTenant();
  const [emails, setEmails] = useState("");
  const [role, setRole] = useState<Role>("member");
  const [results, setResults] = useState<InviteResult[] | null>(null);
  const act = useAction();
  const list = parseEmails(emails);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      if (list.length === 0) throw new ApiError(422, "invalid", "", { email: "is required" });
      if (list.length > MAX_INVITES) throw new ApiError(422, "invalid", "", { email: `at most ${MAX_INVITES} addresses at once` });
      const out: InviteResult[] = [];
      for (const email of list) {
        try {
          const res = await api<{ token: string; emailed?: boolean }>(`${orgPath(org.slug)}/invitations`, { method: "POST", body: { email, role } });
          out.push({ email, link: `${window.location.origin}/invite/${res.token}`, emailed: res.emailed });
        } catch (err) {
          const f = err instanceof ApiError ? Object.values(err.fields)[0] : undefined;
          out.push({ email, error: f ?? (err as Error).message });
        }
      }
      // A single address keeps the form with its error next to the field.
      if (list.length === 1 && out[0]!.error) throw new ApiError(422, "invalid", "", { email: out[0]!.error });
      setResults(out);
    });
  };
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="Invite members"
      description={results ? undefined : "Each invitation link is valid for 7 days and only works for its email address."}
      footer={
        results ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button variant="primary" type="submit" form="invite-form" loading={act.busy}>
              {list.length > 1 ? `Create ${list.length} invitations` : "Create invitation"}
            </Button>
          </>
        )
      }
    >
      {results ? (
        <InviteResults results={results} />
      ) : (
        <form id="invite-form" onSubmit={submit} className="flex flex-col gap-5">
          <ErrorAlert message={act.message} />
          <Field label="Email addresses" hint={`One or more (up to ${MAX_INVITES}), separated by commas or new lines.`} error={act.field("email")}>
            <Textarea value={emails} onChange={(e) => setEmails(e.target.value)} required rows={3} placeholder="name@example.com" />
          </Field>
          <Field label="Role" error={act.field("role")}>
            <Select value={role} onValueChange={setRole} items={assignableRoles(org.role)} />
          </Field>
        </form>
      )}
    </Dialog>
  );
}

const ORG_WIDE = "*";

/** Per-member permission grants, org-wide or for one project. */
function GrantsDialog({ member, onClose }: { member: Member; onClose: () => void }) {
  const { org } = useTenant();
  const base = orgPath(org.slug);
  const [scope, setScope] = useState(ORG_WIDE);
  const catalog = useApi<Catalog>(`${base}/permissions`);
  const projects = useApi<{ projects: Project[] }>(`${base}/projects`);
  const grants = useApi<{ grants: Grant[] }>(`${base}/grants?user=${member.userId}`);
  // What the current user holds in the chosen scope: only that can be granted.
  const mine = useApi<{ permissions: string[] }>(`${base}/access${scope === ORG_WIDE ? "" : `?project=${encodeURIComponent(scope)}`}`);
  const act = useAction();

  const list = grants.data?.grants ?? [];
  const orgGrant = (key: string) => list.find((g) => g.permission === key && !g.project);
  const scopedGrant = (key: string) => list.find((g) => g.permission === key && g.project?.slug === scope);

  const toggle = (key: string, on: boolean) =>
    act.run(async () => {
      if (on) {
        await api(`${base}/grants`, {
          method: "POST",
          body: { userId: member.userId, permission: key, project: scope === ORG_WIDE ? "" : scope },
        });
      } else {
        const g = scope === ORG_WIDE ? orgGrant(key) : scopedGrant(key);
        if (g) await api(`${base}/grants/${g.id}`, { method: "DELETE" });
      }
      grants.reload();
    });

  const scopes = [
    { value: ORG_WIDE, label: "Organization-wide" },
    ...(projects.data?.projects ?? []).map((p) => ({ value: p.slug, label: `Project: ${p.name}` })),
  ];
  const ready = catalog.data && grants.data && mine.data;

  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Permissions of ${member.name}`}
      description={`${roleLabel(member.role)} role. Grants add to the role; they never take anything away.`}
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      <div className="flex flex-col gap-5">
        <Field label="Scope" hint="Organization-wide grants apply to every project.">
          <Select value={scope} onValueChange={setScope} items={scopes} />
        </Field>
        <ErrorAlert message={act.message ?? catalog.error?.message ?? grants.error?.message ?? mine.error?.message ?? projects.error?.message} />
        {!ready && !(catalog.error || grants.error || mine.error) && <Skeleton width="100%" className="h-48" />}
        {ready &&
          catalog.data!.groups.map((g) => {
            const perms = g.permissions.filter((p) => scope === ORG_WIDE || p.scope === "project");
            if (perms.length === 0) return null;
            return (
              <fieldset key={g.module} className="flex flex-col gap-3">
                <legend className="mb-2 font-semibold">{g.label}</legend>
                {perms.map((p) => {
                  const viaRole = roleHas(member.role, p.minRole);
                  const viaOrg = scope !== ORG_WIDE && !!orgGrant(p.key);
                  const granted = scope === ORG_WIDE ? !!orgGrant(p.key) : !!scopedGrant(p.key);
                  const held = mine.data!.permissions.includes(p.key);
                  const note = viaRole ? "Included in the role" : viaOrg ? "Granted organization-wide" : !held ? "You do not hold this permission" : null;
                  return (
                    <div key={p.key} className="flex flex-col gap-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <Checkbox
                          label={p.label}
                          checked={viaRole || viaOrg || granted}
                          disabled={act.busy || viaRole || viaOrg || !held}
                          onCheckedChange={(c) => void toggle(p.key, c === true)}
                        />
                        {p.sensitive && <Badge tone="warn">Sensitive</Badge>}
                        {p.minRole === "" && <Badge>Owner only</Badge>}
                      </div>
                      {(p.sensitive || note) && (
                        <p className="pl-7 text-sm text-ink-2">{[p.sensitive, note].filter(Boolean).join(". ")}</p>
                      )}
                    </div>
                  );
                })}
              </fieldset>
            );
          })}
      </div>
    </Dialog>
  );
}
