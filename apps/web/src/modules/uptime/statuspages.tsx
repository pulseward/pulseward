import { useState, type FormEvent } from "react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Link, useNavigate, useParams } from "react-router";
import { ArrowDown, ArrowUp, Eye, Globe, Plus, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { Textarea } from "@a31labs/rax/textarea";
import { api, ApiError } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { textLink, useApi, useUptime, validId , ProjectField, useDefaultProject } from "./lib";
import { PostView, StatusPageView } from "./public";
import type { Monitor, PageMonitor, Post, PublicPage, StatusPage } from "./types";

export const MANAGE_PAGES = "uptime.statuspages.manage";
const publicURL = (slug: string) => `${window.location.origin}/status/${slug}`;

export function StatusPagesPage() {
  const u = useUptime();
  const navigate = useNavigate();
  const res = useApi<{ pages: StatusPage[] }>(u.api("/status-pages"));
  const can = u.can(MANAGE_PAGES);
  const columns: Column<StatusPage>[] = [
    {
      id: "title",
      header: "Page",
      sortValue: (p) => p.title,
      cell: (p) => (
        <span className="flex max-w-64 min-w-0 flex-col">
          <span className="truncate">{p.title}</span>
          <span className="truncate text-sm font-normal text-ink-2">
            /status/{p.slug}
            {!u.project && ` · ${p.project}`}
          </span>
        </span>
      ),
    },
    { id: "published", header: "Visibility", cell: (p) => (p.published ? <Badge tone="ok">Published</Badge> : <Badge tone="idle">Draft</Badge>), sortValue: (p) => (p.published ? "Published" : "Draft"), hideable: true },
    { id: "monitors", header: "Monitors", numeric: true, cell: (p) => p.monitors.length, sortValue: (p) => p.monitors.length, firstSort: "desc", hideable: true },
    {
      id: "url",
      header: "Public URL",
      sortValue: (p) => (p.published ? publicURL(p.slug) : undefined),
      hideable: true,
      cell: (p) =>
        p.published ? (
          <Copyable
            value={publicURL(p.slug)}
            what="public URL"
            display={
              <a href={`/status/${p.slug}`} target="_blank" rel="noreferrer" className={textLink}>
                Open
              </a>
            }
          />
        ) : null,
    },
  ];
  return (
    <div className="flex flex-col gap-4">
      <PageHeader
        icon={<Globe />}
        title="Status pages"
        actions={
          can && (
            <ButtonLink href={u.href("/status-pages/new")} variant="primary">
              <Plus aria-hidden size={16} /> New status page
            </ButtonLink>
          )
        }
      />
      <DataTable
        description="Public pages at /status/<slug> showing the monitors you choose, under the names you choose. For a custom domain, point a reverse proxy at this server (see the page editor)."
        label="Status pages"
        rows={res.data?.pages ?? []}
        columns={columns}
        getRowId={(p) => p.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={50}
        rowHref={(p) => u.href(`/status-pages/${p.id}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No status pages", description: "Tell your users what works, without giving them access to Pulseward." }}
      />
    </div>
  );
}

/** /status-pages/new and /status-pages/:id */
export function StatusPageEditorPage() {
  const u = useUptime();
  const raw = useParams().id;
  const id = raw === "new" ? null : validId(raw);
  const res = useApi<{ page: StatusPage }>(id && u.api(`/status-pages/${id}`));
  if (raw !== "new" && !id) return <EmptyState title="Status page not found" />;
  if (id && !res.data)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Globe />} title="Status page" />
        {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      </div>
    );
  return <Editor key={res.data?.page.updatedAt ?? "new"} page={res.data?.page ?? null} reload={res.reload} />;
}

function Editor({ page, reload }: { page: StatusPage | null; reload: () => void }) {
  const u = useUptime();
  const navigate = useNavigate();
  const can = u.can(MANAGE_PAGES);
  const monitors = useApi<{ monitors: Monitor[] }>(u.api("/monitors"));
  const [project, setProject] = useState(useDefaultProject("uptime.statuspages.manage"));
  const [title, setTitle] = useState(page?.title ?? "");
  const [slug, setSlug] = useState(page?.slug ?? "");
  const [description, setDescription] = useState(page?.description ?? "");
  const [logoUrl, setLogoUrl] = useState(page?.logoUrl ?? "");
  const [footer, setFooter] = useState(page?.footer ?? "");
  const [showCert, setShowCert] = useState(page?.showCertExpiry ?? false);
  const [published, setPublished] = useState(page?.published ?? false);
  const [picked, setPicked] = useState<PageMonitor[]>(page?.monitors ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | null>(null);
  const [confirm, setConfirm] = useState(false);
  const f = error instanceof ApiError ? error.fields : {};
  const pageProject = page?.project ?? project;
  const available = (monitors.data?.monitors ?? []).filter((m) => (!pageProject || m.project === pageProject) && !picked.some((p) => p.monitorId === m.id));
  const nameOf = (id: string) => monitors.data?.monitors.find((m) => m.id === id)?.name ?? id;
  const move = (i: number, d: number) =>
    setPicked((ps) => {
      const next = [...ps];
      next.splice(i + d, 0, ...next.splice(i, 1));
      return next;
    });

  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const body = { ...(!page && { project }), title, slug, description, logoUrl, footer, showCertExpiry: showCert, published, monitors: picked };
      const r = await api<{ page: StatusPage }>(page ? `${u.apiBase}/status-pages/${page.id}` : `${u.apiBase}/status-pages`, { method: page ? "PUT" : "POST", body });
      if (page) reload();
      else navigate(u.href(`/status-pages/${r.page.id}`));
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <PageHeader
        icon={<Globe />}
        title={page?.title ?? "New status page"}
        breadcrumbs={[{ label: "Status pages", href: u.href("/status-pages") }, { label: page?.title ?? "New" }]}
        actions={
          page && (
            <div className="flex flex-wrap gap-2">
              <ButtonLink href={u.href(`/status-pages/${page.id}/preview`)}>
                <Eye aria-hidden size={16} /> Preview
              </ButtonLink>
              {page.published && (
                <ButtonLink href={`/status/${page.slug}`} target="_blank" rel="noreferrer">
                  <Globe aria-hidden size={16} /> Open public page
                </ButtonLink>
              )}
            </div>
          )
        }
      />
      {page && (
        <div className="text-sm">
          Public URL: <Copyable value={publicURL(page.slug)} what="public URL" mono />
          {!page.published && <span className="text-ink-2"> (not published yet)</span>}
        </div>
      )}
      <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
        <fieldset disabled={!can} className="m-0 flex flex-col gap-6 border-0 p-0">
          <Panel title="Page">
            <div className="flex flex-col gap-5">
              {!page && <ProjectField value={project} onChange={setProject} permission="uptime.statuspages.manage" error={f.project} />}
              <Field label="Title" error={f.title}>
                <Input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={100} placeholder="Acme status" />
              </Field>
              <Field label="Slug" hint={`The page is served at /status/${slug || "<slug>"}.`} error={f.slug}>
                <Input mono value={slug} onChange={(e) => setSlug(e.target.value.toLowerCase())} maxLength={60} placeholder="acme" />
              </Field>
              <Field label="Description" error={f.description}>
                <Textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={3} />
              </Field>
              <Field label="Logo URL" hint="https:// image, loaded by visitors' browsers (no referrer)." error={f.logoUrl}>
                <Input type="url" mono value={logoUrl} onChange={(e) => setLogoUrl(e.target.value)} placeholder="https://acme.example/logo.svg" />
              </Field>
              <Field label="Footer" hint="Shown at the bottom, e.g. a contact or support link." error={f.footer}>
                <Textarea value={footer} onChange={(e) => setFooter(e.target.value)} rows={2} maxLength={1000} />
              </Field>
              <Checkbox label="Show certificate expiry (days) next to monitors that use TLS" checked={showCert} onCheckedChange={(v) => setShowCert(v)} />
              <Checkbox label="Published: anyone with the link can see the page" checked={published} onCheckedChange={(v) => setPublished(v)} />
            </div>
          </Panel>
          <Panel title="Monitors" description="Only the names and groups you set here are public; targets and error messages never are.">
            <div className="flex flex-col gap-4">
              {picked.map((p, i) => (
                <div key={p.monitorId} className="flex flex-col gap-2 rounded-[10px] border border-line p-3">
                  <div className="flex items-center gap-1">
                    <span className="min-w-0 flex-1 truncate text-sm text-ink-2">Monitor: {nameOf(p.monitorId)}</span>
                    <IconButton label="Move up" icon={<ArrowUp />} variant="ghost" size="sm" disabled={i === 0} onClick={() => move(i, -1)} />
                    <IconButton label="Move down" icon={<ArrowDown />} variant="ghost" size="sm" disabled={i === picked.length - 1} onClick={() => move(i, 1)} />
                    <IconButton label={`Remove ${p.displayName}`} icon={<Trash2 />} variant="ghost" size="sm" onClick={() => setPicked((ps) => ps.filter((_, j) => j !== i))} />
                  </div>
                  <div className="grid gap-3 sm:grid-cols-2">
                    <Field label="Public name" error={f[`monitors.${i}.displayName`]}>
                      <Input value={p.displayName} onChange={(e) => setPicked((ps) => ps.map((x, j) => (j === i ? { ...x, displayName: e.target.value } : x)))} />
                    </Field>
                    <Field label="Group" hint="Optional, e.g. API" error={f[`monitors.${i}.group`]}>
                      <Input value={p.group} onChange={(e) => setPicked((ps) => ps.map((x, j) => (j === i ? { ...x, group: e.target.value } : x)))} />
                    </Field>
                  </div>
                </div>
              ))}
              {f.monitors && <Alert tone="danger">Monitors: {f.monitors}</Alert>}
              {available.length > 0 ? (
                <Select
                  aria-label="Add a monitor"
                  placeholder="Add a monitor…"
                  value=""
                  onValueChange={(v) => {
                    const m = available.find((x) => x.id === v);
                    if (m) setPicked((ps) => [...ps, { monitorId: m.id, displayName: m.name, group: ps.at(-1)?.group ?? "" }]);
                  }}
                  items={available.map((m) => ({ value: m.id, label: m.name }))}
                />
              ) : (
                picked.length === 0 && <p className="m-0 text-sm text-ink-2">No monitors to add{pageProject ? ` in ${pageProject}` : ""}.</p>
              )}
            </div>
          </Panel>
        </fieldset>
        {error && Object.keys(f).length === 0 && <Alert tone="danger">{error.message}</Alert>}
        {can && (
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" type="submit" loading={busy}>
              {page ? "Save page" : "Create page"}
            </Button>
            {page && (
              <Button variant="danger" onClick={() => setConfirm(true)}>
                <Trash2 aria-hidden size={16} /> Delete page
              </Button>
            )}
          </div>
        )}
      </form>
      {page && <Posts page={page} can={can} onChange={reload} />}
      {page && (
        <Panel title="Custom domain">
          <p className="m-0 text-sm">
            Serve the page as <span className="font-mono">status.example.com</span> with a reverse proxy in front of Pulseward: rewrite <span className="font-mono">/</span> to{" "}
            <span className="font-mono">/status/{page.slug}</span> and pass <span className="font-mono">/assets/*</span> and{" "}
            <span className="font-mono">/api/v1/uptime/public/*</span> through unchanged. Caddy:
          </p>
          <pre className="mt-3 overflow-x-auto rounded-[6px] bg-surface-2 p-3 font-mono text-sm">{`status.example.com {
  @page path /
  rewrite @page /status/${page.slug}
  reverse_proxy pulseward:8080
}`}</pre>
        </Panel>
      )}
      {page && (
        <ConfirmDialog
          open={confirm}
          onOpenChange={setConfirm}
          title={`Delete "${page.title}"?`}
          description="The public page and its posts are deleted; its link stops working."
          confirmLabel="Delete page"
          onConfirm={async () => {
            await api(`${u.apiBase}/status-pages/${page.id}`, { method: "DELETE" });
            navigate(u.href("/status-pages"));
          }}
        />
      )}
    </div>
  );
}

const STATUSES = ["investigating", "identified", "monitoring", "resolved", "update"].map((s) => ({ value: s, label: s.charAt(0).toUpperCase() + s.slice(1) }));
const IMPACTS = [
  { value: "major", label: "Major outage" },
  { value: "minor", label: "Minor issue" },
  { value: "maintenance", label: "Maintenance" },
  { value: "none", label: "Announcement" },
];

function Posts({ page, can, onChange }: { page: StatusPage; can: boolean; onChange: () => void }) {
  const u = useUptime();
  const [title, setTitle] = useState("");
  const [impact, setImpact] = useState("major");
  const [status, setStatus] = useState("investigating");
  const [body, setBody] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error | null>(null);
  const f = error instanceof ApiError ? error.fields : {};
  const create = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api(`${u.apiBase}/status-pages/${page.id}/posts`, { method: "POST", body: { title, impact, status: impact === "none" ? "update" : status, body } });
      setTitle("");
      setBody("");
      onChange();
    } catch (e) {
      setError(e as Error);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Panel title="Incidents and announcements" description="Written for visitors and shown on the public page (open ones and those resolved in the last 14 days).">
      <div className="flex flex-col gap-6">
        {(page.posts ?? []).map((p) => (
          <PostItem key={p.id} page={page} post={p} can={can} onChange={onChange} />
        ))}
        {can && (
          <form onSubmit={(ev) => void create(ev)} noValidate className="flex flex-col gap-4 rounded-[10px] border border-line p-4">
            <h3 className="m-0 text-base font-semibold">New post</h3>
            <Field label="Title" error={f.title}>
              <Input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} placeholder="Elevated error rates" />
            </Field>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field label="Impact" error={f.impact}>
                <Select value={impact} onValueChange={(v) => setImpact(v ?? "major")} items={IMPACTS} />
              </Field>
              {impact !== "none" && (
                <Field label="Status" error={f.status}>
                  <Select value={status} onValueChange={(v) => setStatus(v ?? "investigating")} items={STATUSES} />
                </Field>
              )}
            </div>
            <Field label="Message" error={f.body}>
              <Textarea value={body} onChange={(e) => setBody(e.target.value)} rows={3} />
            </Field>
            {error && Object.keys(f).length === 0 && <Alert tone="danger">{error.message}</Alert>}
            <div>
              <Button type="submit" variant="primary" loading={busy}>
                Publish post
              </Button>
            </div>
          </form>
        )}
      </div>
    </Panel>
  );
}

function PostItem({ page, post, can, onChange }: { page: StatusPage; post: Post; can: boolean; onChange: () => void }) {
  const u = useUptime();
  const [status, setStatus] = useState(post.resolvedAt ? "update" : "monitoring");
  const [body, setBody] = useState("");
  const [error, setError] = useState<Error | null>(null);
  const [confirm, setConfirm] = useState(false);
  const f = error instanceof ApiError ? error.fields : {};
  const add = async (ev: FormEvent) => {
    ev.preventDefault();
    setError(null);
    try {
      await api(`${u.apiBase}/status-pages/${page.id}/posts/${post.id}/updates`, { method: "POST", body: { status, body } });
      setBody("");
      onChange();
    } catch (e) {
      setError(e as Error);
    }
  };
  return (
    <div className="flex flex-col gap-3 border-b border-line pb-6">
      <PostView post={post} />
      {can && (
        <form onSubmit={(ev) => void add(ev)} noValidate className="grid items-end gap-2 sm:grid-cols-[10rem_1fr_auto_auto]">
          <Field label="Status">
            <Select value={status} onValueChange={(v) => setStatus(v ?? "update")} items={STATUSES} />
          </Field>
          <Field label="Update" error={f.body ?? f.status}>
            <Input value={body} onChange={(e) => setBody(e.target.value)} placeholder="We deployed a fix." />
          </Field>
          <Button type="submit">Add update</Button>
          <IconButton label={`Delete "${post.title}"`} icon={<Trash2 />} variant="ghost" onClick={() => setConfirm(true)} />
        </form>
      )}
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title={`Delete "${post.title}"?`}
        description="The post and its updates disappear from the public page."
        confirmLabel="Delete post"
        onConfirm={async () => {
          await api(`${u.apiBase}/status-pages/${page.id}/posts/${post.id}`, { method: "DELETE" });
          onChange();
        }}
      />
    </div>
  );
}

/** Dashboard preview, also of unpublished pages. */
export function StatusPagePreviewPage() {
  const u = useUptime();
  const id = validId(useParams().id);
  const res = useApi<PublicPage>(id && u.api(`/status-pages/${id}/preview`));
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <Alert tone="info" title="Preview">
        This is how visitors see the page.{" "}
        <Link to={u.href(`/status-pages/${id}`)} className={textLink}>
          Back to the editor
        </Link>
      </Alert>
      {res.error && <Alert tone="danger">{res.error.message}</Alert>}
      {res.data && <StatusPageView page={res.data} />}
    </div>
  );
}
