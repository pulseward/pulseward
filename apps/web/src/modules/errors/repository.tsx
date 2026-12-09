// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { FolderGit2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { ListSkeleton, useAction } from "@/kernel/data";
import { LoadError, useApi, useProjectErrors } from "./lib";
import type { Repository } from "./types";

type Form = Omit<Repository, "provider"> & { provider: Repository["provider"] | "" };

const EMPTY: Form = { url: "", provider: "", defaultBranch: "main", stackRoot: "", sourceRoot: "" };

const PROVIDERS = [
  { value: "", label: "Detect from the address" },
  { value: "github", label: "GitHub" },
  { value: "gitlab", label: "GitLab" },
  { value: "bitbucket", label: "Bitbucket" },
  { value: "gitea", label: "Gitea, Forgejo, Codeberg" },
];

/** A project's source repository: stack frames link to their file and line, and the issue page names suspect commits. */
export function RepositoryPage() {
  const e = useProjectErrors();
  const path = `${e.projectApi}/repository`;
  const res = useApi<{ repository: Repository | null }>(path);
  const [edit, setEdit] = useState<Form | null>(null);
  const [confirm, setConfirm] = useState(false);
  const act = useAction();
  const toast = useToast();
  if (res.error) return <LoadError title="Could not load the repository" error={res.error} retry={res.reload} />;
  const saved = res.data && (res.data.repository ?? EMPTY);
  const v = edit ?? saved;
  const set = (patch: Partial<Form>) => v && setEdit({ ...v, ...patch });

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (!v) return;
    void act.run(async () => {
      await api(path, { method: "PUT", body: v });
      setEdit(null);
      res.reload();
      toast.show({ title: "Repository saved", tone: "ok", duration: 4000 });
    });
  };

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader
        icon={<FolderGit2 />}
        title="Repository"
        description="Link in-app stack frames to their source, and see the commits of the event's release that changed those files."
      />
      <form onSubmit={submit}>
        <Panel
          title={`Repository of ${e.project.name}`}
          description="Frames link to the file at the release's newest commit when sentry-cli set-commits sent the commits, else at the default branch. Suspect commits need the changed files that sentry-cli releases set-commits --local sends."
          footer={
            <div className="flex flex-wrap gap-2">
              <Button variant="primary" type="submit" loading={act.busy} disabled={!v}>
                Save
              </Button>
              {res.data?.repository && (
                <Button variant="danger" onClick={() => setConfirm(true)}>
                  Remove
                </Button>
              )}
            </div>
          }
        >
          {!v && <ListSkeleton rows={4} />}
          {v && (
            <div className="flex flex-col gap-5">
              {act.message && <Alert tone="danger">{act.message}</Alert>}
              <Field label="Repository address" error={act.field("url")} hint="The https address of the repository's web page.">
                <Input type="url" value={v.url} onChange={(ev) => set({ url: ev.target.value })} placeholder="https://github.com/acme/web" maxLength={500} />
              </Field>
              <Field label="Provider" error={act.field("provider")} hint="Decides the link layout; self-hosted GitLab or Gitea under another name need it set.">
                <Select aria-label="Provider" className="w-full sm:w-64" value={v.provider} onValueChange={(p) => set({ provider: p as Form["provider"] })} items={PROVIDERS} />
              </Field>
              <Field label="Default branch" error={act.field("defaultBranch")} hint="Used when the release has no commits.">
                <Input value={v.defaultBranch} onChange={(ev) => set({ defaultBranch: ev.target.value })} placeholder="main" maxLength={200} className="w-full sm:w-64" />
              </Field>
              <Field
                label="Stack trace root"
                error={act.field("stackRoot")}
                hint="Optional code mapping: the path prefix of frames to replace, e.g. /srv/app/ or app:///. Frames outside it get no link."
              >
                <Input value={v.stackRoot} onChange={(ev) => set({ stackRoot: ev.target.value })} placeholder="/srv/app/" maxLength={500} />
              </Field>
              <Field label="Source code root" error={act.field("sourceRoot")} hint="The repository folder those frames live in, e.g. backend/ in a monorepo.">
                <Input value={v.sourceRoot} onChange={(ev) => set({ sourceRoot: ev.target.value })} placeholder="backend/" maxLength={500} />
              </Field>
            </div>
          )}
        </Panel>
      </form>
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title="Remove the repository?"
        description="Stack frames no longer link to the source. Commits sent by sentry-cli stay, and suspect commits keep working."
        confirmLabel="Remove repository"
        onConfirm={async () => {
          setConfirm(false);
          await act.run(async () => {
            await api(path, { method: "DELETE" });
            setEdit(null);
            res.reload();
          });
        }}
      />
    </div>
  );
}
