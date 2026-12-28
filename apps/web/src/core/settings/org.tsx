// SPDX-License-Identifier: AGPL-3.0-only

import { useRef, useState, type FormEvent } from "react";
import { Link, Outlet, useNavigate, useSearchParams } from "react-router";
import { Check, Plus, Settings } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useToast } from "@a31labs/rax/toast";
import { TagInput } from "@a31labs/rax/tag-input";
import { api, orgPath } from "@/kernel/api";
import { useSession, useTenant } from "@/kernel/context";
import { modules } from "@/modules";
import { moduleEnabled } from "@/core/shell/routing";
import { passkeysAvailable } from "@/core/auth/routes";
import {
  ErrorAlert,
  NameSlugDialog,
  ProductsPanel,
  ROLES,
  SettingsNav,
  roleHas,
  roleLabel,
  useAction,
  useApi,
  type Catalog,
  type Member,
  type Org,
  type Permission,
  type Project,
} from "./lib";

/** Layout of /:org/settings with the settings sub-navigation. */
export function OrgSettingsLayout() {
  const { org, can } = useTenant();
  const items = [
    { value: "general", label: "General", show: can("tenancy.org.view") },
    { value: "members", label: "Members", show: can("tenancy.members.view") },
    { value: "roles", label: "Roles", show: can("tenancy.org.view") },
    { value: "projects", label: "Projects", show: can("tenancy.org.view") },
    { value: "notifications", label: "Notifications", show: can("notify.channels.view") },
    { value: "audit", label: "Audit log", show: can("audit.log.view") },
    { value: "usage", label: "Usage", show: can("usage.org.view") },
    { value: "archive", label: "Archive", show: can("archive.settings.manage") },
  ].filter((i) => i.show);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Settings />} title="Organization settings" />
      <SettingsNav base={`/${org.slug}/settings`} items={items} />
      <Outlet />
    </div>
  );
}

export function OrgGeneralPage() {
  const { org, can, refresh } = useTenant();
  const navigate = useNavigate();
  const res = useApi<Org>(orgPath(org.slug));
  const canManage = can("tenancy.org.manage");
  const [name, setName] = useState<string | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const toast = useToast();
  const act = useAction();

  if (!res.data) return res.state === "error" ? <Alert tone="danger">{res.error?.message}</Alert> : <Skeleton width="100%" className="h-64" />;
  const data = res.data;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      await api(orgPath(org.slug), { method: "PATCH", body: { name: name ?? data.name } });
      setName(null);
      res.reload();
      toast.show({ title: "Settings saved", tone: "ok", duration: 4000 });
      refresh();
    });
  };

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <form onSubmit={submit}>
        <Panel
          title="General"
          footer={
            canManage && (
              <Button variant="primary" type="submit" loading={act.busy}>
                Save
              </Button>
            )
          }
        >
          <div className="flex flex-col gap-5">
            <ErrorAlert message={act.message} />
            <Field label="Name" error={act.field("name")}>
              <Input value={name ?? data.name} readOnly={!canManage} onChange={(e) => setName(e.target.value)} maxLength={100} />
            </Field>
            <Field label="Slug" hint="Used in URLs. It cannot be changed.">
              <Input mono value={org.slug} readOnly />
            </Field>
          </div>
        </Panel>
      </form>
      <SecurityPanel org={data} canManage={can("tenancy.org.security")} onSaved={() => res.reload()} />
      <ProductsPanel
        disabled={data.disabledModules}
        canManage={canManage}
        description="Disabled products are hidden for every member: in the navigation, the overviews, entity pages and setup prompts."
        save={async (disabledModules) => {
          await api(orgPath(org.slug), { method: "PATCH", body: { disabledModules } });
          res.reload();
          refresh();
        }}
      />
      {can("tenancy.org.delete") && (
        <Panel title="Delete organization" description="Deletes every project with all of its data, members and API keys. This cannot be undone.">
          <div>
            <Button variant="danger" onClick={() => setConfirmDelete(true)}>
              Delete organization
            </Button>
          </div>
          {confirmDelete && <DeleteOrgDialog onClose={() => setConfirmDelete(false)} onDeleted={() => navigate("/")} />}
        </Panel>
      )}
    </div>
  );
}

/** Deleting an org needs its slug typed in; the server checks it too. */
function DeleteOrgDialog({ onClose, onDeleted }: { onClose: () => void; onDeleted: () => void }) {
  const { org } = useTenant();
  const [confirm, setConfirm] = useState("");
  const act = useAction();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      await api(orgPath(org.slug), { method: "DELETE", body: { confirm } });
      onDeleted();
    });
  };
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Delete ${org.name}?`}
      description="Every project, environment, API key, member and all collected data of this organization are deleted for good. The audit log keeps its entries."
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="danger" type="submit" form="delete-org" loading={act.busy} disabled={confirm !== org.slug}>
            Delete organization
          </Button>
        </>
      }
    >
      <form id="delete-org" onSubmit={submit} className="flex flex-col gap-5">
        <ErrorAlert message={act.message} />
        <Field label={`Type ${org.slug} to confirm`} error={act.field("confirm")}>
          <Input mono value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" autoFocus />
        </Field>
      </form>
    </Dialog>
  );
}

type Policy = Pick<Org, "requireTwoFactor" | "allowedSignIn" | "allowedEmailDomains">;
const DOMAIN_RE = /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;

/** Org security policy: 2FA, allowed sign-in methods, allowed invitation domains. */
export function SecurityPanel({ org, canManage, onSaved }: { org: Org; canManage: boolean; onSaved: () => void }) {
  const { org: tenant, can, refresh } = useTenant();
  const { user } = useSession();
  const providers = useApi<{ providers: { id: string; label: string }[]; passkeyOrigin?: string }>("/api/v1/auth/providers");
  const members = useApi<{ members: Member[] }>(can("tenancy.members.view") ? `${orgPath(tenant.slug)}/members` : null);
  const [edit, setEdit] = useState<Policy | null>(null);
  const toast = useToast();
  const act = useAction();
  const v = edit ?? { requireTwoFactor: org.requireTwoFactor, allowedSignIn: org.allowedSignIn, allowedEmailDomains: org.allowedEmailDomains };
  const methods = [
    { id: "password", label: "Email and password" },
    ...(passkeysAvailable(providers.data?.passkeyOrigin) ? [{ id: "passkey", label: "Passkey" }] : []),
    ...(providers.data?.providers ?? []),
  ];
  // Saved methods that are not offered now (provider gone, passkeys not usable here) stay visible, so they can be removed.
  for (const id of v.allowedSignIn) if (!methods.some((m) => m.id === id)) methods.push({ id, label: id === "passkey" ? "Passkey (not available here)" : `${id} (not configured)` });
  const without2FA = members.data?.members.filter((m) => !m.twoFactorEnabled).length ?? 0;
  const toggle = (id: string, on: boolean) =>
    setEdit({ ...v, allowedSignIn: on ? [...v.allowedSignIn, id] : v.allowedSignIn.filter((x) => x !== id) });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      await api(orgPath(tenant.slug), { method: "PATCH", body: v });
      setEdit(null);
      onSaved();
      toast.show({ title: "Sign-in policy saved", tone: "ok", duration: 4000 });
      refresh();
    });
  };

  return (
    <form onSubmit={submit}>
      <Panel
        title="Security"
        description="Requirements every member's session must meet. Members who do not meet them lose access until they do; they see what is missing."
        footer={
          canManage && (
            <Button variant="primary" type="submit" loading={act.busy}>
              Save
            </Button>
          )
        }
      >
        <div className="flex flex-col gap-5">
          <ErrorAlert message={act.message} />
          <Field
            label="Two-factor authentication"
            error={act.field("requireTwoFactor")}
            hint={
              user && !user.twoFactorEnabled
                ? "Enable two-factor authentication on your own account before requiring it."
                : "Members without two-factor authentication lose access until they enable it."
            }
          >
            <Checkbox
              label="Require two-factor authentication for every member"
              checked={v.requireTwoFactor}
              disabled={!canManage}
              onCheckedChange={(c) => setEdit({ ...v, requireTwoFactor: c === true })}
            />
          </Field>
          {without2FA > 0 && (
            <Alert tone={v.requireTwoFactor ? "danger" : "warn"}>
              <Link className="underline" to={`/${tenant.slug}/settings/members?twofactor=off`}>
                {without2FA} {without2FA === 1 ? "member has" : "members have"} no two-factor authentication
              </Link>
              {v.requireTwoFactor ? " and cannot open this organization until they enable it." : " and would lose access if you require it."}
            </Alert>
          )}
          <FieldGroup
            label="Allowed sign-in methods"
            error={act.field("allowedSignIn")}
            hint="None selected: any method. Your current sign-in method must stay allowed. Members signed in another way are asked to sign in again with an allowed method."
          >
            <div className="flex flex-col gap-2">
              {methods.map((m) => (
                <Checkbox
                  key={m.id}
                  label={m.label}
                  checked={v.allowedSignIn.includes(m.id)}
                  disabled={!canManage}
                  onCheckedChange={(c) => toggle(m.id, c === true)}
                />
              ))}
            </div>
          </FieldGroup>
          <Field
            label="Allowed email domains"
            error={act.field("allowedEmailDomains")}
            hint="Invitations can only go to these domains (e.g. example.com). Empty: any. Existing members are not affected."
          >
            <TagInput
              mono
              value={v.allowedEmailDomains}
              readOnly={!canManage}
              placeholder={canManage ? "Add a domain and press Enter" : undefined}
              validate={(t) => (DOMAIN_RE.test(t.toLowerCase()) ? undefined : "Not a domain")}
              onValueChange={(d) => setEdit({ ...v, allowedEmailDomains: d.map((x) => x.toLowerCase()) })}
            />
          </Field>
        </div>
      </Panel>
    </form>
  );
}

export function OrgProjectsPage() {
  const { org, can, refresh } = useTenant();
  const navigate = useNavigate();
  const res = useApi<{ projects: Project[] }>(`${orgPath(org.slug)}/projects`);
  const canManage = can("tenancy.projects.manage");
  const canDelete = can("tenancy.projects.delete");
  // ?new (the top bar's "Create project") opens the dialog right away.
  const [params, setParams] = useSearchParams();
  const fromTopBar = params.has("new");
  const [creating, setCreating] = useState(fromTopBar);
  const created = useRef<string | null>(null);
  const [renaming, setRenaming] = useState<Project | null>(null);
  const [deleting, setDeleting] = useState<Project | null>(null);

  const columns: Column<Project>[] = [
    { id: "name", header: "Name", cell: (p) => p.name, sortValue: (p) => p.name, subtitle: (p) => p.slug },
    {
      id: "products",
      header: "Products",
      hideable: true,
      hideBelow: "sm",
      // The project's view of moduleEnabled: products the org or the project disables are left out.
      cell: (p) => {
        const on = modules.filter((m) => moduleEnabled(m.id, org, [p], p.slug));
        return on.length ? (
          <div className="flex flex-wrap gap-1">
            {on.map((m) => (
              <Badge key={m.id}>{m.label}</Badge>
            ))}
          </div>
        ) : (
          <span className="text-ink-3">None</span>
        );
      },
    },
  ];
  if (canManage || canDelete)
    columns.push({
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (p) => (
        <div className="flex justify-end gap-2">
          {canManage && (
            <ButtonLink size="sm" variant="ghost" href={`/${org.slug}/${p.slug}/settings`}>
              Settings
            </ButtonLink>
          )}
          {canManage && (
            <Button size="sm" variant="ghost" onClick={() => setRenaming(p)}>
              Rename
            </Button>
          )}
          {canDelete && (
            <Button size="sm" variant="ghost" onClick={() => setDeleting(p)}>
              Delete
            </Button>
          )}
        </div>
      ),
    });

  return (
    <>
      <DataTable
        label="Projects"
        title="Projects"
        rows={res.data?.projects ?? []}
        columns={columns}
        getRowId={(p) => p.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        rowHref={(p) => `/${org.slug}/${p.slug}`}
        onRowNavigate={(href) => navigate(href)}
        empty={{ title: "No projects yet", description: "Create a project for each application you monitor." }}
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setCreating(true)}>
              <Plus aria-hidden size={16} /> New project
            </Button>
          )
        }
      />
      {creating && (
        <NameSlugDialog
          open
          onOpenChange={(o) => {
            setCreating(o);
            if (o) return;
            if (created.current) navigate(`/${org.slug}/connect?project=${encodeURIComponent(created.current)}`); // the next step: connect the app
            else if (fromTopBar) setParams({}, { replace: true });
          }}
          title="New project"
          submitLabel="Create project"
          onSubmit={async (v) => {
            const r = await api<{ project: Project }>(`${orgPath(org.slug)}/projects`, { method: "POST", body: v });
            created.current = r.project.slug;
            refresh();
          }}
        />
      )}
      {renaming && (
        <NameSlugDialog
          open
          onOpenChange={(o) => !o && setRenaming(null)}
          title={`Rename ${renaming.name}`}
          submitLabel="Save"
          initial={{ name: renaming.name, slug: renaming.slug }}
          onSubmit={async (v) => {
            await api(`${orgPath(org.slug)}/projects/${encodeURIComponent(renaming.slug)}`, { method: "PATCH", body: v });
            res.reload();
            refresh();
          }}
        />
      )}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={`Delete ${deleting?.name ?? "project"}?`}
        description="The project, its environments, API keys and all collected data are deleted for good."
        confirmLabel="Delete project"
        onConfirm={async () => {
          if (!deleting) return;
          await api(`${orgPath(org.slug)}/projects/${encodeURIComponent(deleting.slug)}`, { method: "DELETE" });
          setDeleting(null);
          res.reload();
            refresh();
        }}
      />
    </>
  );
}

/** Read-only matrix of roles vs permissions. */
export function OrgRolesPage() {
  const { org } = useTenant();
  const res = useApi<Catalog>(`${orgPath(org.slug)}/permissions`);
  if (res.state === "error") return <Alert tone="danger">{res.error?.message}</Alert>;
  const columns: Column<Permission>[] = [
    { id: "label", header: "Permission", cell: (p) => p.label, sortValue: (p) => p.label, subtitle: (p) => (p.sensitive ? <Badge tone="warn">Sensitive</Badge> : null) },
    { id: "scope", header: "Scope", cell: (p) => (p.scope === "org" ? "Organization" : "Project"), sortValue: (p) => p.scope, hideable: true, hideBelow: "sm" },
    ...ROLES.map((role) => ({
      id: role,
      header: roleLabel(role),
      sortValue: (p: Permission) => (roleHas(role, p.minRole) ? 1 : 0),
      firstSort: "desc" as const,
      hideable: true,
      cell: (p: Permission) => (roleHas(role, p.minRole) ? <Check aria-label="Included" size={16} /> : <span className="text-ink-3">–</span>),
    })),
  ];
  return (
    <div className="flex flex-col gap-6">
      <p className="text-ink-2">
        Every member holds one role. Owners hold every permission. Individual permissions can be granted on top, organization-wide or for
        one project, from the member list.
      </p>
      {!res.data && <Skeleton width="100%" className="h-64" />}
      {(res.data?.groups ?? []).map((g) => (
        <DataTable
          key={g.module}
          label="Permissions"
          title={g.label}
          rows={g.permissions}
          columns={columns}
          getRowId={(p) => p.key}
          pageSize={100}
        />
      ))}
    </div>
  );
}
