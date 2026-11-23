import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { CopyField } from "@a31labs/rax/copy-field";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Select } from "@a31labs/rax/select";
import { api, ApiError, projectPath } from "./api";
import { useTenant, type Tenant } from "./context";

export type KeyKind = "ingest" | "upload";

/**
 * The project and the API keys created on a product's Connect page. A key's secret is returned
 * once, so it lives only in this state; switching the project shows that project's keys (none).
 * Without a project filter the user picks one of their projects here.
 */
export function useConnectKey(module: string) {
  const t = useTenant();
  const [picked, setPicked] = useState("");
  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const project: Tenant | null = t.project ?? t.projects.find((p) => p.slug === picked) ?? null;
  return {
    module,
    org: t.org,
    project,
    /** Projects to pick from, or null while the page has a project filter. */
    choices: t.project ? null : t.projects,
    pick: setPicked,
    canCreate: project ? t.canIn(project.slug, "tenancy.keys.manage") : false,
    /** The secret of the key of `kind` created here for the current project, or null. */
    secret: (kind: KeyKind = "ingest") => (project ? (secrets[`${project.slug}/${kind}`] ?? null) : null),
    create: async (kind: KeyKind, name: string) => {
      if (!project) return;
      const res = await api<{ secret: string }>(`${projectPath(t.org.slug, project.slug)}/keys`, { method: "POST", body: { name, module, kind } });
      setSecrets((s) => ({ ...s, [`${project.slug}/${kind}`]: res.secret }));
    },
  };
}

export type ConnectKeyState = ReturnType<typeof useConnectKey>;

/**
 * The key block of a Connect page: a project picker (unfiltered views), then a form creating a key
 * of `kind` for the module, then its main value (`value(secret)`, e.g. the DSN) with a copy button.
 * Users without `tenancy.keys.manage` in the project are told to ask an admin.
 */
export function ConnectKey({
  k,
  kind = "ingest",
  label,
  value,
  defaultName,
  picker = true,
}: {
  k: ConnectKeyState;
  kind?: KeyKind;
  label: string;
  value: (secret: string) => string;
  defaultName: string;
  /** false: a second key block of the page, the project is picked in the first one. */
  picker?: boolean;
}) {
  const [name, setName] = useState(defaultName);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | null>(null);
  const secret = k.secret(kind);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await k.create(kind, name);
    } catch (err) {
      setError(err as Error);
    } finally {
      setBusy(false);
    }
  };
  const nameError = error instanceof ApiError ? error.fields.name : undefined;
  const keysHref = k.project && `/${k.org.slug}/${k.project.slug}/settings/keys`;

  return (
    <div className="flex flex-col gap-3">
      {picker && k.choices && (
        <Field label="Project" className="w-full max-w-md">
          {k.choices.length > 0 ? (
            <Select value={k.project?.slug ?? ""} onValueChange={k.pick} placeholder="Choose a project" items={k.choices.map((p) => ({ value: p.slug, label: p.name }))} />
          ) : (
            <p className="m-0 text-sm text-ink-2">You are not a member of any project yet.</p>
          )}
        </Field>
      )}
      {!k.project ? null : secret ? (
        <>
          <Alert tone="warn">Copy it now: the key is shown only once and cannot be recovered.</Alert>
          <CopyField label={label} value={value(secret)} />
        </>
      ) : k.canCreate ? (
        <form onSubmit={(ev) => void submit(ev)} className="flex flex-col gap-3 sm:flex-row sm:items-end">
          <Field label="Key name" error={nameError} className="w-full max-w-md">
            <Input value={name} onChange={(ev) => setName(ev.target.value)} required maxLength={100} />
          </Field>
          <Button variant="primary" type="submit" loading={busy}>
            Create {label}
          </Button>
        </form>
      ) : (
        <Alert tone="info">You cannot create API keys in {k.project.name}. Ask a project admin for the {label}.</Alert>
      )}
      {error && !nameError && <Alert tone="danger">{error.message}</Alert>}
      {k.canCreate && keysHref && (
        <p className="m-0 text-sm text-ink-2">
          Already have one?{" "}
          <Link to={keysHref} className="text-accent-text underline underline-offset-2">
            Manage the API keys of {k.project!.name}
          </Link>
          .
        </p>
      )}
    </div>
  );
}
