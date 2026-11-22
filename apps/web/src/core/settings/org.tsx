import { useState, type FormEvent } from "react";
import { Outlet, useNavigate } from "react-router";
import { Check, Plus } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { api, orgPath } from "@/kernel/api";
import { useSession, useTenant } from "@/kernel/context";
import {
  ErrorAlert,
  NameSlugDialog,
  ROLES,
  SettingsNav,
  roleHas,
  roleLabel,
  useAction,
  useApi,
  type Catalog,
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
    { value: "audit", label: "Audit log", show: can("audit.log.view") },
  ].filter((i) => i.show);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Organization settings" />
      <SettingsNav base={`/${org.slug}/settings`} items={items} />
      <Outlet />
    </div>
  );
}

export function OrgGeneralPage() {
  const { org, can } = useTenant();
  const { user } = useSession();
  const navigate = useNavigate();
  const res = useApi<Org>(orgPath(org.slug));
  const canManage = can("tenancy.org.manage");
  const [edit, setEdit] = useState<{ name: string; requireTwoFactor: boolean } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [saved, setSaved] = useState(false);
  const act = useAction();

  if (!res.data) return res.state === "error" ? <Alert tone="danger">{res.error?.message}</Alert> : null;
  const v = edit ?? { name: res.data.name, requireTwoFactor: res.data.requireTwoFactor };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setSaved(false);
    void act.run(async () => {
      await api(orgPath(org.slug), { method: "PATCH", body: v });
      setEdit(null);
      res.reload();
      setSaved(true);
      // ponytail: the shell's tenant context has no refresh hook yet; a reload picks up the new name.
      if (v.name !== org.name) navigate(0);
    });
  };

  return (
    <div className="flex flex-col gap-6">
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
            {saved && <Alert tone="ok">Saved.</Alert>}
            <Field label="Name" error={act.field("name")}>
              <Input value={v.name} readOnly={!canManage} onChange={(e) => setEdit({ ...v, name: e.target.value })} maxLength={100} />
            </Field>
            <Field label="Slug" hint="Used in URLs. It cannot be changed.">
              <Input mono value={org.slug} readOnly />
            </Field>
            <Field
              label="Security"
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
          </div>
        </Panel>
      </form>
      {can("tenancy.org.delete") && (
        <Panel title="Delete organization" description="Deletes every project with all of its data, members and API keys. This cannot be undone.">
          <div>
            <Button variant="danger" onClick={() => setConfirmDelete(true)}>
              Delete organization
            </Button>
          </div>
          <ConfirmDialog
            open={confirmDelete}
            onOpenChange={setConfirmDelete}
            title={`Delete ${org.name}?`}
            description="Every project, environment, API key and all collected data of this organization are deleted for good."
            confirmLabel="Delete organization"
            onConfirm={async () => {
              await api(orgPath(org.slug), { method: "DELETE" });
              navigate("/");
            }}
          />
        </Panel>
      )}
    </div>
  );
}

export function OrgProjectsPage() {
  const { org, can } = useTenant();
  const navigate = useNavigate();
  const res = useApi<{ projects: Project[] }>(`${orgPath(org.slug)}/projects`);
  const canManage = can("tenancy.projects.manage");
  const [creating, setCreating] = useState(false);
  const [renaming, setRenaming] = useState<Project | null>(null);
  const [deleting, setDeleting] = useState<Project | null>(null);

  const columns: Column<Project>[] = [
    { id: "name", header: "Name", cell: (p) => p.name, sortValue: (p) => p.name, subtitle: (p) => p.slug },
  ];
  if (canManage)
    columns.push({
      id: "actions",
      header: "",
      cell: (p) => (
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={() => setRenaming(p)}>
            Rename
          </Button>
          <Button size="sm" variant="ghost" onClick={() => setDeleting(p)}>
            Delete
          </Button>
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
          onOpenChange={setCreating}
          title="New project"
          submitLabel="Create project"
          onSubmit={async (v) => {
            await api(`${orgPath(org.slug)}/projects`, { method: "POST", body: v });
            res.reload();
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
    { id: "label", header: "Permission", cell: (p) => p.label, subtitle: (p) => (p.sensitive ? <Badge tone="warn">Sensitive</Badge> : null) },
    { id: "scope", header: "Scope", cell: (p) => (p.scope === "org" ? "Organization" : "Project") },
    ...ROLES.map((role) => ({
      id: role,
      header: roleLabel(role),
      cell: (p: Permission) => (roleHas(role, p.minRole) ? <Check aria-label="Included" size={16} /> : <span className="text-ink-3">–</span>),
    })),
  ];
  return (
    <div className="flex flex-col gap-6">
      <p className="text-ink-2">
        Every member holds one role. Owners hold every permission. Individual permissions can be granted on top, organization-wide or for
        one project, from the member list.
      </p>
      {(res.data?.groups ?? []).map((g) => (
        <DataTable
          key={g.module}
          label={g.label}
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
