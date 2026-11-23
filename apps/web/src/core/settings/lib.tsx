import { useEffect, useState, type FormEvent } from "react";
import { useLocation, useNavigate } from "react-router";
import { Button } from "@a31labs/rax/button";
import { Dialog } from "@a31labs/rax/dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Alert } from "@a31labs/rax/alert";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Panel } from "@a31labs/rax/panel";
import { Tabs } from "@a31labs/rax/tabs";
import { ApiError, api } from "@/kernel/api";
import type { Role } from "@/kernel/context";
import { modules } from "@/modules";

// API shapes of core/tenancy and core/audit.
export type Org = {
  id: string;
  slug: string;
  name: string;
  role: Role;
  requireTwoFactor: boolean;
  /** Allowed sign-in methods ("password", provider IDs); empty = any. */
  allowedSignIn: string[];
  /** Email domains invitations may go to; empty = any. */
  allowedEmailDomains: string[];
  /** Product module IDs hidden for the whole org. */
  disabledModules: string[];
};
/** `disabledModules`: product module IDs hidden while this project is selected (omitted when none). */
export type Project = { id: string; slug: string; name: string; disabledModules?: string[] };
export type Environment = { id: string; slug: string; name: string };
export type Member = {
  userId: string;
  name: string;
  email: string;
  avatarUrl?: string;
  twoFactorEnabled: boolean;
  role: Role;
  joinedAt: string;
};
export type Invitation = { id: string; email: string; role: Role; invitedBy: string | null; createdAt: string; expiresAt: string };
export type Grant = { id: string; userId: string; permission: string; project: Project | null; grantedBy: string | null; createdAt: string };
export type Permission = { key: string; label: string; scope: "org" | "project"; minRole: Role | ""; sensitive?: string; requires: string[] };
export type Catalog = { roles: Role[]; groups: { module: string; label: string; permissions: Permission[] }[] };
export type ApiKey = {
  id: string;
  name: string;
  module: string;
  kind: "ingest" | "upload";
  prefix: string;
  createdBy: string | null;
  createdAt: string;
  lastUsedAt: string | null;
  revokedAt: string | null;
};
export type AuditEvent = {
  id: string;
  action: string;
  actor: { type: string; id: string; name?: string; email?: string };
  projectId: string | null;
  targetType: string;
  targetId: string;
  meta: Record<string, unknown>;
  ip: string;
  userAgent: string;
  createdAt: string;
};

export const ROLES: Role[] = ["viewer", "member", "admin", "owner"];
export const roleLabel = (r: string) => r.charAt(0).toUpperCase() + r.slice(1);
const rank = (r: Role | "") => ROLES.indexOf(r as Role);
/** Mirrors kernel.Registry.RoleHas. */
export const roleHas = (role: Role, minRole: Role | "") => role === "owner" || (minRole !== "" && rank(role) >= rank(minRole));
/** Roles a user with `mine` may hand out (never above their own). */
export const assignableRoles = (mine: Role) => ROLES.filter((r) => rank(r) <= rank(mine)).map((r) => ({ value: r, label: roleLabel(r) }));

export const slugify = (s: string) =>
  s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40);

/** GET path (null = skip). Keeps the last data while reloading. */
export function useApi<T>(path: string | null) {
  const [state, setState] = useState<{ key: string; data?: T; error?: Error }>();
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!path) return;
    const ac = new AbortController();
    const key = path;
    api<T>(path, { signal: ac.signal }).then(
      (data) => setState({ key, data }),
      (error: Error) => {
        if (!ac.signal.aborted) setState({ key, error });
      },
    );
    return () => ac.abort();
  }, [path, n]);
  const current = state?.key === path ? state : undefined;
  return {
    data: current?.data,
    error: current?.error,
    state: (current?.error ? "error" : current?.data ? "ready" : "loading") as "ready" | "loading" | "error",
    reload: () => setN((x) => x + 1),
  };
}

/** Submit handler with ApiError capture: `fields` go next to inputs, `message` into an Alert. */
export function useAction() {
  const [error, setError] = useState<ApiError | Error | null>(null);
  const [busy, setBusy] = useState(false);
  const run = async (fn: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(e instanceof Error ? e : new Error(String(e)));
    } finally {
      setBusy(false);
    }
  };
  const field = (name: string) => (error instanceof ApiError ? error.fields[name] : undefined);
  const hasFieldErrors = error instanceof ApiError && Object.keys(error.fields).length > 0;
  const message = error && !hasFieldErrors ? error.message : undefined;
  return { run, busy, field, message, reset: () => setError(null) };
}

export function ErrorAlert({ message }: { message?: string }) {
  return message ? <Alert tone="danger">{message}</Alert> : null;
}

/** Name + slug inputs; the slug follows the name until edited (create only). */
export function NameSlugFields({
  name,
  slug,
  onChange,
  field,
  autoSlug,
  slugHint,
}: {
  name: string;
  slug: string;
  onChange: (name: string, slug: string) => void;
  field: (f: string) => string | undefined;
  autoSlug: boolean;
  slugHint?: string;
}) {
  return (
    <>
      <Field label="Name" error={field("name")}>
        <Input value={name} onChange={(e) => onChange(e.target.value, autoSlug ? slugify(e.target.value) : slug)} required maxLength={100} />
      </Field>
      <Field label="Slug" hint={slugHint ?? "Lowercase letters, digits and hyphens, used in URLs."} error={field("slug")}>
        <Input mono value={slug} onChange={(e) => onChange(name, e.target.value.toLowerCase())} required maxLength={40} />
      </Field>
    </>
  );
}

/** Dialog to create or rename something with a name and a slug. */
export function NameSlugDialog({
  open,
  onOpenChange,
  title,
  submitLabel,
  initial,
  onSubmit,
}: {
  open: boolean;
  onOpenChange: (o: boolean) => void;
  title: string;
  submitLabel: string;
  initial?: { name: string; slug: string };
  onSubmit: (v: { name: string; slug: string }) => Promise<void>;
}) {
  const [v, setV] = useState(initial ?? { name: "", slug: "" });
  const [touched, setTouched] = useState(false);
  const act = useAction();
  const formId = `form-${title.replace(/\W+/g, "-")}`;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      await onSubmit(v);
      onOpenChange(false);
    });
  };
  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title={title}
      footer={
        <>
          <Button onClick={() => onOpenChange(false)}>Cancel</Button>
          <Button variant="primary" type="submit" form={formId} loading={act.busy}>
            {submitLabel}
          </Button>
        </>
      }
    >
      <form id={formId} onSubmit={submit} className="flex flex-col gap-5">
        <ErrorAlert message={act.message} />
        <NameSlugFields
          name={v.name}
          slug={v.slug}
          field={act.field}
          autoSlug={!initial && !touched}
          onChange={(name, slug) => {
            if (slug !== v.slug && name === v.name) setTouched(true);
            setV({ name, slug });
          }}
        />
      </form>
    </Dialog>
  );
}

/** Settings sub-navigation: tabs linking to `${base}/${value}`; the first item is the index route. */
export function SettingsNav({ base, items }: { base: string; items: { value: string; label: string }[] }) {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const first = items[0]?.value ?? "";
  const segment = pathname.slice(base.length).split("/")[1] ?? "";
  const current = items.some((i) => i.value === segment) ? segment : first;
  return <Tabs value={current} onValueChange={(v) => navigate(v === first ? base : `${base}/${v}`)} items={items} />;
}

/**
 * The products shown in the dashboard (org or project): unchecked ones are disabled, i.e. hidden.
 * Saves `{disabledModules}` through `save`; ingest and APIs keep working.
 */
export function ProductsPanel({ disabled, canManage, description, save }: {
  disabled: string[];
  canManage: boolean;
  description: string;
  save: (disabledModules: string[]) => Promise<void>;
}) {
  const [edit, setEdit] = useState<string[] | null>(null);
  const [saved, setSaved] = useState(false);
  const act = useAction();
  const v = edit ?? disabled;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setSaved(false);
    void act.run(async () => {
      await save(v); // ponytail: the edit stays as is; the reloaded tenant then shows the same list
      setSaved(true);
    });
  };
  return (
    <form onSubmit={submit}>
      <Panel
        title="Products"
        description={description}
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
          <Field label="Enabled products" error={act.field("disabledModules")} hint="Data keeps arriving for disabled products; they are only hidden.">
            <div className="flex flex-col gap-2">
              {modules.map((m) => (
                <Checkbox
                  key={m.id}
                  label={m.label}
                  checked={!v.includes(m.id)}
                  disabled={!canManage}
                  onCheckedChange={(c) => setEdit(c === true ? v.filter((x) => x !== m.id) : [...v, m.id])}
                />
              ))}
            </div>
          </Field>
        </div>
      </Panel>
    </form>
  );
}
