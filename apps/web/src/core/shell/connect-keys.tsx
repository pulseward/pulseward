// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { CodeBlock } from "@a31labs/rax/code-block";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Select } from "@a31labs/rax/select";
import { api, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { useAction } from "@/kernel/data";
import type { ModuleDef } from "@/kernel/module";

type Created = { app: string; ci: string; done: string[] };

/**
 * "Create keys for all products": one ingest key per product with `ingest.env` (and its upload key
 * for CI where it has one) in one step, shown once as a ready `.env` block for the app and a
 * separate block for CI. Keys stay separate per product: a DSN may be public, the others are secret.
 */
export function AllKeys({ products }: { products: ModuleDef[] }) {
  const t = useTenant();
  const choices = t.projects.filter((p) => t.canIn(p.slug, "tenancy.keys.manage"));
  const [picked, setPicked] = useState("");
  const project = t.project ?? choices.find((p) => p.slug === picked) ?? null;
  const withEnv = products.filter((m) => m.ingest?.env);
  const [chosen, setChosen] = useState<string[]>(() => withEnv.map((m) => m.id));
  const [upload, setUpload] = useState(true);
  const [name, setName] = useState("");
  const [created, setCreated] = useState<Created | null>(null);
  const act = useAction();
  const canCreate = project ? t.canIn(project.slug, "tenancy.keys.manage") : false;
  const uploads = withEnv.filter((m) => chosen.includes(m.id) && m.ingest?.upload?.env);
  if (withEnv.length === 0) return null;

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (!project) return;
    const origin = window.location.origin;
    const where = { org: t.org.slug, project: project.slug };
    const label = name.trim() || project.name;
    const res: Created = { app: "", ci: "", done: [] };
    void act.run(async () => {
      const create = (module: string, kind: "ingest" | "upload", keyName: string) =>
        api<{ secret: string }>(`${projectPath(t.org.slug, project.slug)}/keys`, { method: "POST", body: { name: keyName, module, kind } }).then((r) => r.secret);
      try {
        // Sequential: a failure stops here, and the keys created so far are still shown.
        for (const m of withEnv.filter((m) => chosen.includes(m.id))) {
          const key = await create(m.id, "ingest", `${label} (${m.label})`);
          res.app += `# ${m.label}\n${await m.ingest!.env!(key, origin, where)}\n\n`;
          res.done.push(`${m.label} ingest key`);
          if (upload && m.ingest!.upload?.env) {
            const secret = await create(m.id, "upload", `${label} (${m.label} ${m.ingest!.upload.label}, CI)`);
            res.ci += `# ${m.label}: ${m.ingest!.upload.label} (CI only)\n${await m.ingest!.upload.env(secret, origin, where)}\n\n`;
            res.done.push(`${m.label} upload key`);
          }
        }
      } finally {
        if (res.done.length > 0) setCreated(res);
      }
    });
  };

  if (created)
    return (
      <div className="flex flex-col gap-4">
        <Alert tone="warn">Copy these now: the keys are shown only once and cannot be recovered.</Alert>
        {act.error && <Alert tone="danger">Stopped after {created.done.join(", ")}: {act.error.message}</Alert>}
        <CodeBlock title={`.env of ${project?.name ?? "the app"} (server side; only the DSN may go into a browser bundle)`} language="shell" code={created.app.trim()} />
        {created.ci && <CodeBlock title="CI only (secret, never in the app or the repository)" language="shell" code={created.ci.trim()} />}
        <div>
          <Button onClick={() => setCreated(null)}>Done</Button>
        </div>
      </div>
    );

  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
      {!t.project && (
        <Field label="Project" className="w-full max-w-md">
          {choices.length > 0 ? (
            <Select value={project?.slug ?? ""} onValueChange={setPicked} placeholder="Choose a project" items={choices.map((p) => ({ value: p.slug, label: p.name }))} />
          ) : (
            <p className="m-0 text-sm text-ink-2">You cannot create API keys in any project. Ask a project admin.</p>
          )}
        </Field>
      )}
      {project && !canCreate ? (
        <Alert tone="info">You cannot create API keys in {project.name}. Ask a project admin.</Alert>
      ) : (
        project && (
          <>
            <FieldGroup label="Products" error={act.field("module")}>
              {withEnv.map((m) => (
                <Checkbox
                  key={m.id}
                  label={m.label}
                  checked={chosen.includes(m.id)}
                  onCheckedChange={(on) => setChosen((c) => (on ? [...c, m.id] : c.filter((x) => x !== m.id)))}
                />
              ))}
              {uploads.length > 0 && (
                <Checkbox
                  label={`Also upload keys for CI (${uploads.map((m) => `${m.label} ${m.ingest!.upload!.label}`).join(", ")})`}
                  checked={upload}
                  onCheckedChange={setUpload}
                />
              )}
            </FieldGroup>
            <Field label="Used by" hint="Prefix of the key names, e.g. the app or server." error={act.field("name")} className="w-full max-w-md">
              <Input value={name} onChange={(ev) => setName(ev.target.value)} placeholder={project.name} maxLength={60} />
            </Field>
            {act.error && <Alert tone="danger">{act.error.message}</Alert>}
            <div>
              <Button variant="primary" type="submit" loading={act.busy} disabled={chosen.length === 0}>
                Create keys
              </Button>
            </div>
          </>
        )
      )}
    </form>
  );
}
