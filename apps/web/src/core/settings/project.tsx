// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Outlet, useNavigate } from "react-router";
import { FolderCog, KeyRound, Plus } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { CopyField } from "@a31labs/rax/copy-field";
import { Copyable } from "@/kernel/copy";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Select } from "@a31labs/rax/select";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { api, orgPath, projectPath } from "@/kernel/api";
import { useTenant, type Tenant, type TenantContext } from "@/kernel/context";
import { modules } from "@/modules";
import { ErrorAlert, NameSlugDialog, NameSlugFields, ProductsPanel, SettingsNav, useAction, useApi, type ApiKey, type Environment } from "./lib";

/** The current project; project settings routes only render inside /:org/:project. */
function useProject(): NonNullable<TenantContext["project"]> {
  const { project } = useTenant();
  if (!project) throw new Error("project settings outside a project route");
  return project;
}

export function ProjectSettingsLayout() {
  const { org, can } = useTenant();
  const project = useProject();
  const items = [
    { value: "general", label: "General", show: can("tenancy.project.view") },
    { value: "environments", label: "Environments", show: can("tenancy.project.view") },
    { value: "keys", label: "API keys", show: can("tenancy.keys.manage") },
  ].filter((i) => i.show);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<FolderCog />} title={`${project.name} settings`} />
      <SettingsNav base={`/${org.slug}/${project.slug}/settings`} items={items} />
      <Outlet />
    </div>
  );
}

export function ProjectGeneralPage() {
  const { org, can, refresh } = useTenant();
  const project = useProject();
  const navigate = useNavigate();
  const canManage = can("tenancy.projects.manage");
  const canDelete = can("tenancy.projects.delete");
  const [v, setV] = useState({ name: project.name, slug: project.slug });
  const [confirmDelete, setConfirmDelete] = useState(false);
  const act = useAction();
  const path = `${orgPath(org.slug)}/projects/${encodeURIComponent(project.slug)}`;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      const res = await api<{ project: Tenant }>(path, { method: "PATCH", body: v });
      if (res.project.slug !== project.slug) navigate(`/${org.slug}/${res.project.slug}/settings`, { replace: true });
      else refresh();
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
            {canManage ? (
              <NameSlugFields
                name={v.name}
                slug={v.slug}
                field={act.field}
                autoSlug={false}
                onChange={(name, slug) => setV({ name, slug })}
                slugHint="Used in URLs. Changing it breaks existing links to this project."
              />
            ) : (
              <>
                <Field label="Name">
                  <Input value={project.name} readOnly />
                </Field>
                <Field label="Slug">
                  <Input mono value={project.slug} readOnly />
                </Field>
              </>
            )}
          </div>
        </Panel>
      </form>
      <ProductsPanel
        disabled={project.disabledModules ?? []}
        canManage={canManage}
        description="Disabled products are hidden while this project is selected and on its overview. Across all projects a product stays visible while any project has it enabled."
        save={async (disabledModules) => {
          await api(path, { method: "PATCH", body: { disabledModules } });
          refresh();
        }}
      />
      {canDelete && (
        <Panel title="Delete project" description="Deletes the project with its environments, API keys and all collected data. This cannot be undone.">
          <div>
            <Button variant="danger" onClick={() => setConfirmDelete(true)}>
              Delete project
            </Button>
          </div>
          <ConfirmDialog
            open={confirmDelete}
            onOpenChange={setConfirmDelete}
            title={`Delete ${project.name}?`}
            description="The project, its environments, API keys and all collected data are deleted for good. Apps still sending with its keys are rejected."
            confirmLabel="Delete project"
            onConfirm={async () => {
              await api(path, { method: "DELETE" });
              refresh(); // else the project pickers keep it
              navigate(`/${org.slug}`);
            }}
          />
        </Panel>
      )}
    </div>
  );
}

export function EnvironmentsPage() {
  const { org, can, refresh } = useTenant();
  const project = useProject();
  const base = `${projectPath(org.slug, project.slug)}/environments`;
  const res = useApi<{ environments: Environment[] }>(base);
  const canManage = can("tenancy.environments.manage");
  const [creating, setCreating] = useState(false);
  const [renaming, setRenaming] = useState<Environment | null>(null);
  const [deleting, setDeleting] = useState<Environment | null>(null);

  const columns: Column<Environment>[] = [{ id: "name", header: "Name", cell: (e) => e.name, sortValue: (e) => e.name, subtitle: (e) => e.slug }];
  if (canManage)
    columns.push({
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (e) => (
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={() => setRenaming(e)}>
            Rename
          </Button>
          <Button size="sm" variant="ghost" onClick={() => setDeleting(e)}>
            Delete
          </Button>
        </div>
      ),
    });

  return (
    <>
      <DataTable
        label="Environments"
        title="Environments"
        description="Data sent to the project is tagged with one of these environments."
        rows={res.data?.environments ?? []}
        columns={columns}
        getRowId={(e) => e.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        empty={{ title: "No environments" }}
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setCreating(true)}>
              <Plus aria-hidden size={16} /> New environment
            </Button>
          )
        }
      />
      {creating && (
        <NameSlugDialog
          open
          onOpenChange={setCreating}
          title="New environment"
          submitLabel="Create environment"
          onSubmit={async (v) => {
            await api(base, { method: "POST", body: v });
            res.reload();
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
            await api(`${base}/${renaming.id}`, { method: "PATCH", body: v });
            res.reload();
            refresh();
          }}
        />
      )}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={`Delete ${deleting?.name ?? "environment"}?`}
        description="Data already collected for this environment keeps its environment name, but it no longer shows up in the environment switcher."
        confirmLabel="Delete environment"
        onConfirm={async () => {
          if (!deleting) return;
          await api(`${base}/${deleting.id}`, { method: "DELETE" });
          setDeleting(null);
          res.reload();
            refresh();
        }}
      />
    </>
  );
}

export function ApiKeysPage() {
  const { org } = useTenant();
  const project = useProject();
  const base = `${projectPath(org.slug, project.slug)}/keys`;
  const res = useApi<{ keys: ApiKey[] }>(base);
  const [creating, setCreating] = useState(false);
  const [revoking, setRevoking] = useState<ApiKey | null>(null);

  const columns: Column<ApiKey>[] = [
    { id: "name", header: "Name", cell: (k) => k.name, sortValue: (k) => k.name },
    { id: "module", header: "Product", cell: (k) => modules.find((m) => m.id === k.module)?.label ?? k.module, sortValue: (k) => modules.find((m) => m.id === k.module)?.label ?? k.module, hideable: true },
    { id: "kind", header: "Type", cell: (k) => (k.kind === "upload" ? <Badge tone="warn">Upload (secret)</Badge> : <Badge>Ingest</Badge>), sortValue: (k) => k.kind, hideable: true, hideBelow: "sm" },
    { id: "prefix", header: "Key", cell: (k) => <Copyable value={k.prefix} what="key prefix" mono display={<code className="font-mono">{k.prefix}…</code>} />, sortValue: (k) => k.prefix, hideable: true, hideBelow: "md" },
    { id: "created", header: "Created", cell: (k) => <RelativeTime date={k.createdAt} />, sortValue: (k) => k.createdAt, firstSort: "desc", hideable: true, hideBelow: "lg" },
    {
      id: "used",
      header: "Last used",
      cell: (k) => (k.lastUsedAt ? <RelativeTime date={k.lastUsedAt} /> : "Never"),
      sortValue: (k) => k.lastUsedAt,
      firstSort: "desc",
      hideable: true,
      hideBelow: "md",
    },
    {
      id: "status",
      header: "Status",
      cell: (k) => (k.revokedAt ? <Badge tone="idle">Revoked</Badge> : <Badge tone="ok">Active</Badge>),
      sortValue: (k) => (k.revokedAt ? "Revoked" : "Active"),
      hideable: true,
    },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (k) =>
        !k.revokedAt && (
          <div className="flex justify-end">
            <Button size="sm" variant="ghost" onClick={() => setRevoking(k)}>
              Revoke
            </Button>
          </div>
        ),
    },
  ];

  return (
    <>
      <DataTable
        label="API keys"
        title="API keys"
        description="Keys let your applications send data to one product of this project. They cannot read anything."
        rows={res.data?.keys ?? []}
        columns={columns}
        getRowId={(k) => k.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        empty={{ title: "No API keys", description: "Create a key for each application that sends data." }}
        actions={
          <Button variant="primary" onClick={() => setCreating(true)}>
            <KeyRound aria-hidden size={16} /> New API key
          </Button>
        }
      />
      {creating && (
        <CreateKeyDialog
          base={base}
          onClose={() => {
            setCreating(false);
            res.reload();
          }}
        />
      )}
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(o) => !o && setRevoking(null)}
        title={`Revoke ${revoking?.name ?? "API key"}?`}
        description="Applications using this key are rejected immediately. This cannot be undone."
        confirmLabel="Revoke key"
        onConfirm={async () => {
          if (!revoking) return;
          await api(`${base}/${revoking.id}`, { method: "DELETE" });
          setRevoking(null);
          res.reload();
        }}
      />
    </>
  );
}

function CreateKeyDialog({ base, onClose }: { base: string; onClose: () => void }) {
  const { moduleEnabled } = useTenant();
  const products = modules.filter((m) => m.ingest && (moduleEnabled?.(m.id) ?? true));
  const [name, setName] = useState("");
  const [module, setModule] = useState(products[0]?.id ?? "");
  const [kind, setKind] = useState<"ingest" | "upload">("ingest");
  const upload = products.find((m) => m.id === module)?.ingest?.upload;
  const [secret, setSecret] = useState<string | null>(null);
  const act = useAction();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      const res = await api<{ secret: string }>(base, { method: "POST", body: { name, module, kind: upload ? kind : "ingest" } });
      setSecret(res.secret);
    });
  };
  const def = products.find((m) => m.id === module)?.ingest;
  const connect = upload && kind === "upload" ? upload.connection : def?.connection;
  const connection = secret ? (connect?.(secret, window.location.origin) ?? []) : [];
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="New API key"
      className="w-[min(760px,calc(100vw-32px))]"
      footer={
        secret ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button variant="primary" type="submit" form="key-form" loading={act.busy}>
              Create key
            </Button>
          </>
        )
      }
    >
      {secret ? (
        <div className="flex flex-col gap-5">
          <Alert tone="warn">Copy the key now. It is shown only once and cannot be recovered.</Alert>
          <CopyField showLabel label="API key" value={secret} />
          {connection.map((c) => (
            <CopyField key={c.label} showLabel label={c.label} value={c.value} />
          ))}
        </div>
      ) : (
        <form id="key-form" onSubmit={submit} className="flex flex-col gap-5">
          <ErrorAlert message={act.message} />
          <Field label="Name" hint="Where the key is used, e.g. the application or server." error={act.field("name")}>
            <Input value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} />
          </Field>
          <Field label="Product" hint="A key only sends data to this product." error={act.field("module")}>
            <Select value={module} onValueChange={setModule} items={products.map((m) => ({ value: m.id, label: m.label }))} />
          </Field>
          {upload && (
            <Field
              label="Type"
              hint={kind === "upload" ? "Secret: keep it in CI or server config, never in client code." : "Sends events. Safe to ship in client code."}
              error={act.field("kind")}
            >
              <Select
                value={kind}
                onValueChange={(v) => setKind(v as "ingest" | "upload")}
                items={[
                  { value: "ingest", label: "Ingest: send events" },
                  { value: "upload", label: `Upload: ${upload.label}` },
                ]}
              />
            </Field>
          )}
        </form>
      )}
    </Dialog>
  );
}
