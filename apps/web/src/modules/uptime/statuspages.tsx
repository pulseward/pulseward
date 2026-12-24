// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { SortableList } from "@a31labs/rax/sortable-list";
import { Link, useNavigate, useParams } from "react-router";
import { Eye, Globe, Pencil, Plus, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Checkbox } from "@a31labs/rax/checkbox";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { Dialog } from "@a31labs/rax/dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Select } from "@a31labs/rax/select";
import { Textarea } from "@a31labs/rax/textarea";
import { useToast } from "@a31labs/rax/toast";
import { useLeaveGuard, useUnsaved } from "@/kernel/unsaved";
import { api, ApiError, withQuery } from "@/kernel/api";
import { withProjectColumn } from "@/kernel/project-column";
import { DetailFallback, useAction, useCursorList } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { textLink, useApi, useUptime, validId, ProjectField, useDefaultProject } from "./lib";
import { PostView, StatusPageView } from "./public";
import type { Incident, Monitor, PageMonitor, Post, PublicPage, StatusPage, Subscriber } from "./types";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { statusPostMarkdown } from "./ai";

const ACCESS: { value: StatusPage["access"]; label: string; hint: string }[] = [
  { value: "public", label: "Everyone with the link", hint: "No sign-in and no password." },
  { value: "password", label: "Visitors with the password", hint: "One password for everyone; share it with the link." },
  { value: "members", label: "Members only", hint: "Signed-in users who may see Uptime in this project. Not available on a custom domain or with email updates." },
];

export const MANAGE_PAGES = "uptime.statuspages.manage";
/** A slug suggested from a page title: lowercase letters, digits and dashes (the server's rule). */
const slugify = (t: string) =>
  t
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[\u0300-\u036f]/g, "")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 60)
    .replace(/-+$/, "");
const publicUrl = (p: Pick<StatusPage, "slug" | "domain">) => (p.domain ? `https://${p.domain}/` : `${window.location.origin}/status/${p.slug}`);

export function StatusPagesPage() {
  const u = useUptime();
  const navigate = useNavigate();
  const res = useApi<{ pages: StatusPage[] }>(u.api("/status-pages"));
  const can = u.can(MANAGE_PAGES);
  const columns: Column<StatusPage>[] = withProjectColumn(!u.project, [
    {
      id: "title",
      header: "Page",
      sortValue: (p) => p.title,
      cell: (p) => (
        <span className="flex max-w-64 min-w-0 flex-col">
          <span className="truncate" title={p.title}>{p.title}</span>
          <span className="truncate text-sm font-normal text-ink-2" title={p.domain || `/status/${p.slug}`}>{p.domain || `/status/${p.slug}`}</span>
        </span>
      ),
    },
    { id: "published", header: "Visibility", cell: (p) => (p.published ? <Badge tone="ok">{p.access === "password" ? "Password" : p.access === "members" ? "Members" : "Published"}</Badge> : <Badge tone="idle">Draft</Badge>), sortValue: (p) => (p.published ? p.access : "draft"), hideable: true },
    { id: "monitors", header: "Monitors", numeric: true, cell: (p) => p.monitors.length, sortValue: (p) => p.monitors.length, firstSort: "desc", hideable: true },
    { id: "subscribers", header: "Subscribers", numeric: true, cell: (p) => p.subscribers, sortValue: (p) => p.subscribers, firstSort: "desc", hideable: true },
    {
      id: "url",
      header: "Public URL",
      sortValue: (p) => (p.published ? publicUrl(p) : undefined),
      hideable: true,
      cell: (p) =>
        p.published ? (
          <Copyable
            value={publicUrl(p)}
            what="public URL"
            display={
              <a href={publicUrl(p)} target="_blank" rel="noreferrer" className={textLink}>
                Open
              </a>
            }
          />
        ) : null,
    },
  ]);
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
        description="Pages at /status/<slug> showing the monitors you choose, under the names you choose: for everyone, with a password, or for members only. A page can also have its own domain, and visitors can subscribe by email."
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
  const res = useApi<{ page: StatusPage; mailEnabled: boolean }>(id && u.api(`/status-pages/${id}`));
  if (raw !== "new" && !res.data)
    return (
      <DetailFallback
        res={id ? res : { error: new ApiError(404, "not_found", "Not found"), reload: res.reload }}
        header={<PageHeader icon={<Globe />} title="Status page" />}
        what="status page"
        description="It may have been deleted, or it belongs to a project you cannot see."
        back={{ label: "Back to status pages", href: u.href("/status-pages") }}
      />
    );
  return <Editor key={res.data?.page.id ?? "new"} page={res.data?.page ?? null} mailEnabled={res.data?.mailEnabled} reload={res.reload} />;
}

function Editor({ page, mailEnabled, reload }: { page: StatusPage | null; mailEnabled?: boolean; reload: () => void }) {
  const u = useUptime();
  const navigate = useNavigate();
  const can = page ? u.canIn(page.project, MANAGE_PAGES) : u.can(MANAGE_PAGES);
  const monitors = useApi<{ monitors: Monitor[] }>(u.api("/monitors"));
  const [project, setProject] = useState(useDefaultProject("uptime.statuspages.manage"));
  const [title, setTitle] = useState(page?.title ?? "");
  const [slug, setSlug] = useState(page?.slug ?? "");
  const [slugEdited, setSlugEdited] = useState(!!page);
  const toast = useToast();
  const [description, setDescription] = useState(page?.description ?? "");
  const [logoUrl, setLogoUrl] = useState(page?.logoUrl ?? "");
  const [footer, setFooter] = useState(page?.footer ?? "");
  const [showCert, setShowCert] = useState(page?.showCertExpiry ?? false);
  const [published, setPublished] = useState(page?.published ?? false);
  const [domain, setDomain] = useState(page?.domain ?? "");
  const [subscriptions, setSubscriptions] = useState(page?.subscriptions ?? true);
  const [access, setAccess] = useState<StatusPage["access"]>(page?.access ?? "public");
  const [password, setPassword] = useState("");
  const [picked, setPicked] = useState<PageMonitor[]>(page?.monitors ?? []);
  const [saves, setSaves] = useState(0);
  const guard = useLeaveGuard(useUnsaved({ project, title, slug, description, logoUrl, footer, showCert, published, domain, subscriptions, access, password, picked }, saves));
  const act = useAction();
  const { busy } = act;
  const [confirm, setConfirm] = useState(false);
  const f = act.fields;
  const pageProject = page?.project ?? project;
  const available = (monitors.data?.monitors ?? []).filter((m) => (!pageProject || m.project === pageProject) && !picked.some((p) => p.monitorId === m.id));
  // A group's own monitors (not the group row): the group's name becomes their section on the page.
  const groupsToAdd = (monitors.data?.monitors ?? []).filter((g) => g.type === "group" && available.some((m) => m.parentId === g.id));
  const add = (list: Monitor[], group?: string) =>
    setPicked((ps) => [...ps, ...list.map((m) => ({ monitorId: m.id, displayName: m.name, group: group ?? ps.at(-1)?.group ?? "" }))]);
  const nameOf = (id: string) => monitors.data?.monitors.find((m) => m.id === id)?.name ?? id;

  const save = async (ev: FormEvent) => {
    ev.preventDefault();
    await act.run(async () => {
        const body = { ...(!page && { project }), title, slug, description, logoUrl, footer, showCertExpiry: showCert, published, domain, access, ...(access === "password" && password && { password }), subscriptions: access !== "members" && subscriptions, monitors: picked };
        const r = await api<{ page: StatusPage }>(page ? `${u.apiBase}/status-pages/${page.id}` : `${u.apiBase}/status-pages`, { method: page ? "PUT" : "POST", body });
        setPassword("");
        setSaves((n) => n + 1);
        toast.show({ title: page ? "Status page saved" : "Status page created", tone: "ok", duration: 4000 });
        if (page) reload();
        else guard.leave(() => navigate(u.href(`/status-pages/${r.page.id}`)));
    });
  };

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      {guard.dialog}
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
                <ButtonLink href={publicUrl(page)} target="_blank" rel="noreferrer">
                  <Globe aria-hidden size={16} /> Open public page
                </ButtonLink>
              )}
            </div>
          )
        }
      />
      {page && (
        <div className="text-sm">
          Public URL: <Copyable value={publicUrl(page)} what="public URL" mono />
          {!page.published && <span className="text-ink-2"> (not published yet)</span>}
        </div>
      )}
      <form onSubmit={(ev) => void save(ev)} noValidate className="flex flex-col gap-6">
        <fieldset disabled={!can} className="m-0 flex min-w-0 flex-col gap-6 border-0 p-0">
          <Panel title="Page">
            <div className="flex flex-col gap-5">
              {!page && <ProjectField value={project} onChange={(p) => (setProject(p), p !== project && setPicked([]))} permission="uptime.statuspages.manage" error={f.project} />}
              <Field label="Title" error={f.title}>
                <Input
                  value={title}
                  onChange={(e) => {
                    setTitle(e.target.value);
                    if (!slugEdited) setSlug(slugify(e.target.value));
                  }}
                  maxLength={100}
                  placeholder="Acme status"
                />
              </Field>
              <Field label="Slug" hint={`The page is served at /status/${slug || "<slug>"}.`} error={f.slug}>
                <Input mono value={slug} onChange={(e) => {
                    setSlug(e.target.value.toLowerCase());
                    setSlugEdited(true);
                  }} maxLength={60} placeholder="acme" />
              </Field>
              <Field label="Custom domain" hint="Optional: serve the page at the root of your own domain, e.g. status.example.com. Setup below, after saving." error={f.domain}>
                <Input mono value={domain} onChange={(e) => setDomain(e.target.value.toLowerCase())} maxLength={253} placeholder="status.example.com" />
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
              <Checkbox label="Published: the page opens at its public URL" checked={published} onCheckedChange={(v) => setPublished(v)} />
              <Field label="Who can see it" hint={ACCESS.find((a) => a.value === access)?.hint} error={f.access}>
                <Select value={access} onValueChange={(v) => setAccess(v as StatusPage["access"])} items={ACCESS.map(({ value, label }) => ({ value, label }))} />
              </Field>
              {page && page.access === "public" && access === "password" && subscriptions && page.subscribers > 0 && (
                <Alert tone="warn" title={`${page.subscribers} ${page.subscribers === 1 ? "person keeps" : "people keep"} getting this page's emails`}>
                  They subscribed while the page was public and need no password for it. Remove them under Subscribers below, or turn email updates off.
                </Alert>
              )}
              {access === "password" && (
                <Field
                  label="Page password"
                  hint={page?.access === "password" ? "Leave empty to keep the current one. A new password locks out everyone who entered the old one." : "At least 8 characters. It is stored hashed and cannot be shown again."}
                  error={f.password}
                >
                  <Input type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} maxLength={200} />
                </Field>
              )}
              {access !== "members" && <Checkbox label="Visitors can subscribe to email updates (incident posts and status changes)" checked={subscriptions} onCheckedChange={(v) => setSubscriptions(v)} />}
              {access !== "members" && subscriptions && mailEnabled === false && (
                <p className="m-0 text-sm text-ink-2">Email is not set up on this instance yet, so the page shows no subscribe form until an admin configures SMTP.</p>
              )}
            </div>
          </Panel>
          <Panel title="Monitors" description="Only the names and groups you set here are public; targets and error messages never are.">
            <div className="flex flex-col gap-4">
              {picked.length > 0 && (
                <SortableList
                  label="Monitors on the page"
                  items={picked}
                  getId={(p) => p.monitorId}
                  itemLabel={(p) => p.displayName || nameOf(p.monitorId)}
                  onReorder={setPicked}
                  renderItem={(p) => {
                    const i = picked.findIndex((x) => x.monitorId === p.monitorId);
                    const update = (patch: Partial<PageMonitor>) => setPicked((ps) => ps.map((x) => (x.monitorId === p.monitorId ? { ...x, ...patch } : x)));
                    return (
                      <div className="flex min-w-0 flex-1 flex-col gap-2">
                        <div className="flex items-center gap-1">
                          <span className="min-w-0 flex-1 truncate text-sm text-ink-2" title={nameOf(p.monitorId)}>Monitor: {nameOf(p.monitorId)}</span>
                          <IconButton label={`Remove ${p.displayName}`} icon={<Trash2 />} variant="ghost" size="sm" onClick={() => setPicked((ps) => ps.filter((x) => x.monitorId !== p.monitorId))} />
                        </div>
                        <div className="grid gap-3 sm:grid-cols-2">
                          <Field label="Public name" error={f[`monitors.${i}.displayName`]}>
                            <Input value={p.displayName} onChange={(e) => update({ displayName: e.target.value })} />
                          </Field>
                          <Field label="Group" hint="Optional, e.g. API" error={f[`monitors.${i}.group`]}>
                            <Input value={p.group} onChange={(e) => update({ group: e.target.value })} />
                          </Field>
                        </div>
                      </div>
                    );
                  }}
                />
              )}
              {f.monitors && <Alert tone="danger">Monitors: {f.monitors}</Alert>}
              {available.length > 0 ? (
                <div className="flex flex-wrap items-center gap-2">
                  <Select
                    aria-label="Add a monitor"
                    placeholder="Add a monitor…"
                    className="w-full sm:w-64"
                    value=""
                    onValueChange={(v) => {
                      const m = available.find((x) => x.id === v);
                      if (m) add([m]);
                    }}
                    items={available.map((m) => ({ value: m.id, label: m.name }))}
                  />
                  {groupsToAdd.length > 0 && (
                    <Select
                      aria-label="Add a group's monitors"
                      placeholder="Add a group…"
                      className="w-full sm:w-48"
                      value=""
                      onValueChange={(v) => {
                        const g = groupsToAdd.find((x) => x.id === v);
                        if (g) add(available.filter((m) => m.parentId === g.id), g.name);
                      }}
                      items={groupsToAdd.map((g) => ({ value: g.id, label: g.name }))}
                    />
                  )}
                  {available.length > 1 && (
                    <Button size="sm" variant="ghost" onClick={() => add(available.filter((m) => m.type !== "group"))}>
                      <Plus aria-hidden size={16} /> Add all ({available.filter((m) => m.type !== "group").length})
                    </Button>
                  )}
                </div>
              ) : (
                picked.length === 0 && <p className="m-0 text-sm text-ink-2">No monitors to add{pageProject ? ` in ${pageProject}` : ""}.</p>
              )}
            </div>
          </Panel>
        </fieldset>
        {act.message && <Alert tone="danger">{act.message}</Alert>}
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
      {page && <CustomDomain page={page} can={can} />}
      {page && can && <Subscribers page={page} onChange={reload} />}
      {page && (
        <ConfirmDialog
          open={confirm}
          onOpenChange={setConfirm}
          title={`Delete "${page.title}"?`}
          description="The public page and its posts are deleted; its link stops working."
          confirmLabel="Delete page"
          onConfirm={async () => {
            await api(`${u.apiBase}/status-pages/${page.id}`, { method: "DELETE" });
            guard.leave(() => navigate(u.href("/status-pages")));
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

function Posts({ page, can, onChange: pageChanged }: { page: StatusPage; can: boolean; onChange: () => void }) {
  const u = useUptime();
  const list = useCursorList<Post>(u.api(`/status-pages/${page.id}/posts`), "posts", { next: "nextCursor", param: "before" });
  const onChange = () => {
    list.reload();
    pageChanged();
  };
  const [title, setTitle] = useState("");
  const [impact, setImpact] = useState("major");
  const [status, setStatus] = useState("investigating");
  const [body, setBody] = useState("");
  const act = useAction();
  const { busy } = act;
  const f = act.fields;
  const create = async (ev: FormEvent) => {
    ev.preventDefault();
    await act.run(async () => {
        await api(`${u.apiBase}/status-pages/${page.id}/posts`, { method: "POST", body: { title, impact, status: impact === "none" ? "update" : status, body } });
        setTitle("");
        setBody("");
        onChange();
    });
  };
  return (
    <Panel title="Incidents and announcements" description="Written for visitors: open ones and those resolved in the last 14 days show on the public page, all of them in its incident history.">
      <div className="flex flex-col gap-6">
        {list.rows.map((p) => (
          <PostItem key={p.id} page={page} post={p} can={can} onChange={onChange} />
        ))}
        {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
        {list.next && (
          <Button className="self-start" onClick={() => void list.loadMore()} loading={list.loadingMore}>
            Load older posts
          </Button>
        )}
        {can && (
          <form onSubmit={(ev) => void create(ev)} noValidate className="flex flex-col gap-4 rounded-panel border border-line p-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="m-0 text-base font-semibold">New post</h3>
              <CopyForAI
                size="sm"
                label="Draft with AI"
                getText={async () => {
                  const r = await api<{ incidents: Incident[] }>(withQuery(`${u.apiBase}/incidents`, { status: "open", project: page.project }));
                  return statusPostMarkdown(page, r.incidents, list.rows);
                }}
              />
            </div>
            <Field label="Title" error={f.title}>
              <Input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} placeholder="Elevated error rates" />
            </Field>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field label="Impact" error={f.impact}>
                <Select value={impact} onValueChange={(v) => setImpact(v)} items={IMPACTS} />
              </Field>
              {impact !== "none" && (
                <Field label="Status" error={f.status}>
                  <Select value={status} onValueChange={(v) => setStatus(v)} items={STATUSES} />
                </Field>
              )}
            </div>
            <Field label="Message" error={f.body}>
              <Textarea value={body} onChange={(e) => setBody(e.target.value)} rows={3} />
            </Field>
            {act.message && <Alert tone="danger">{act.message}</Alert>}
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
  const act = useAction();
  const [confirm, setConfirm] = useState(false);
  const [editing, setEditing] = useState(false);
  const f = act.fields;
  const add = async (ev: FormEvent) => {
    ev.preventDefault();
    await act.run(async () => {
      await api(`${u.apiBase}/status-pages/${page.id}/posts/${post.id}/updates`, { method: "POST", body: { status, body } });
      setBody("");
      onChange();
    });
  };
  return (
    <div className="flex flex-col gap-3 border-b border-line pb-6">
      <PostView post={post} />
      {can && (
        <form onSubmit={(ev) => void add(ev)} noValidate className="grid items-end gap-2 sm:grid-cols-[10rem_1fr_auto_auto]">
          <Field label="Status">
            <Select value={status} onValueChange={(v) => setStatus(v)} items={STATUSES} />
          </Field>
          <Field label="Update" error={f.body ?? f.status}>
            <Input value={body} onChange={(e) => setBody(e.target.value)} placeholder="We deployed a fix." />
          </Field>
          <Button type="submit" loading={act.busy}>
            Add update
          </Button>
          <IconButton label={`Delete "${post.title}"`} icon={<Trash2 />} variant="ghost" onClick={() => setConfirm(true)} />
        </form>
      )}
      {can && (
        <Button size="sm" variant="ghost" className="self-start" onClick={() => setEditing(true)}>
          <Pencil aria-hidden size={16} /> Edit post
        </Button>
      )}
      {editing && (
        <PostEditDialog
          page={page}
          post={post}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            onChange();
          }}
        />
      )}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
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

/** Corrects a post's title, impact and the text of its updates; subscribers are not mailed again. */
function PostEditDialog({ page, post, onClose, onSaved }: { page: StatusPage; post: Post; onClose: () => void; onSaved: () => void }) {
  const u = useUptime();
  const toast = useToast();
  const [title, setTitle] = useState(post.title);
  const [impact, setImpact] = useState<string>(post.impact);
  const [bodies, setBodies] = useState(post.updates.map((x) => x.body));
  const act = useAction();
  const f = act.fields;
  const base = `${u.apiBase}/status-pages/${page.id}/posts/${post.id}`;
  const save = () =>
    act.run(async () => {
      if (title !== post.title || impact !== post.impact) await api(base, { method: "PUT", body: { title, impact } });
      for (const [i, x] of post.updates.entries())
        if (x.id && bodies[i] !== x.body) await api(`${base}/updates/${x.id}`, { method: "PUT", body: { body: bodies[i] } });
      toast.show({ title: "Post corrected", tone: "ok", duration: 4000 });
      onSaved();
    });
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="Edit post"
      description="For corrections: the public page shows the new text, subscribers are not mailed again."
      footer={
        <Button variant="primary" onClick={() => void save()} loading={act.busy}>
          Save post
        </Button>
      }
    >
      <div className="flex flex-col gap-4">
        <Field label="Title" error={f.title}>
          <Input value={title} onChange={(e) => setTitle(e.target.value)} maxLength={200} />
        </Field>
        <Field label="Impact" error={f.impact}>
          <Select value={impact} onValueChange={setImpact} items={IMPACTS} />
        </Field>
        {post.updates.map((x, i) => (
          <Field key={x.id ?? i} label={`${STATUSES.find((s) => s.value === x.status)?.label ?? x.status} update`} error={f.body}>
            <Textarea value={bodies[i]} onChange={(e) => setBodies((b) => b.map((v, j) => (j === i ? e.target.value : v)))} rows={2} />
          </Field>
        ))}
        {act.message && <Alert tone="danger">{act.message}</Alert>}
      </div>
    </Dialog>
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
      {res.data ? (
        <StatusPageView page={res.data} />
      ) : (
        <DetailFallback
          res={id ? res : { error: new ApiError(404, "not_found", "Not found"), reload: res.reload }}
          header={null}
          what="status page"
          description="It may have been deleted, or it belongs to a project you cannot see."
          back={{ label: "Back to status pages", href: u.href("/status-pages") }}
        />
      )}
    </div>
  );
}

const pulsewardHost = () => window.location.hostname;

/** DNS record, the one-time proxy setup (on-demand TLS) and "Check domain". */
function CustomDomain({ page, can }: { page: StatusPage; can: boolean }) {
  const u = useUptime();
  const [result, setResult] = useState<{ ok: boolean; message: string } | null>(null);
  const act = useAction();
  const host = pulsewardHost();
  const domain = page.domain || "status.example.com";
  const check = () =>
    act.run(async () => {
      setResult(await api<{ ok: boolean; message: string }>(`${u.apiBase}/status-pages/${page.id}/domain-check`, { method: "POST" }));
    });
  const caddy = `{
  on_demand_tls {
    ask http://localhost:8080/api/v1/uptime/public/domains/check
  }
}

${host} {
  reverse_proxy localhost:8080
}

# Status page domains: certificates on demand, only for domains set on a page
https:// {
  tls {
    on_demand
  }
  reverse_proxy localhost:8080
}`;
  return (
    <Panel title="Custom domain" description="Serve the page at the root of your own domain, with a certificate issued automatically.">
      <ol className="m-0 flex list-decimal flex-col gap-4 pl-5 text-sm">
        <li>
          {page.domain ? (
            <>
              Domain: <Copyable value={page.domain} what="domain" mono />
            </>
          ) : (
            "Enter the domain above and save the page."
          )}
        </li>
        <li>
          At your DNS provider, create a <span className="font-semibold">CNAME</span> record for <span className="font-mono">{domain}</span> pointing to{" "}
          <Copyable value={host} what="target host" mono />.
        </li>
        <li className="flex flex-col gap-2">
          <span>
            Once per instance, for every status page: let the proxy in front of Pulseward get certificates on demand. It asks Pulseward which domains belong to a page, so nobody else can
            point a domain here and get a certificate. Caddy (replace <span className="font-mono">localhost:8080</span> with Pulseward&apos;s address; the self-hosted compose file
            has this as an opt-in service: <span className="font-mono">docker compose --profile caddy up -d</span>):
          </span>
          <CodeBlock title="Caddyfile" code={caddy} />
          <span className="text-ink-2">Traefik or nginx: add a route and a certificate for each page domain to the same upstream; Pulseward picks the page by the Host header.</span>
        </li>
        <li className="flex flex-col items-start gap-2">
          <span>Check that the domain reaches this instance:</span>
          <Button onClick={() => void check()} loading={act.busy} disabled={!page.domain || !can}>
            <Globe aria-hidden size={16} /> Check domain
          </Button>
          {result && <Alert tone={result.ok ? "ok" : "warn"}>{result.message}</Alert>}
          {act.error && <Alert tone="danger">{act.field("domain") ?? act.error.message}</Alert>}
        </li>
      </ol>
    </Panel>
  );
}

/** Email subscribers: confirmed count, the list (page managers only) and removal (audited). */
function Subscribers({ page, onChange }: { page: StatusPage; onChange: () => void }) {
  const u = useUptime();
  const res = useApi<{ subscribers: Subscriber[] }>(u.api(`/status-pages/${page.id}/subscribers`));
  const [remove, setRemove] = useState<Subscriber | null>(null);
  const columns: Column<Subscriber>[] = [
    { id: "email", header: "Email", cell: (s) => <Copyable value={s.email} what="email" />, sortValue: (s) => s.email },
    {
      id: "status",
      header: "Status",
      cell: (s) => (s.confirmed ? <Badge tone="ok">Confirmed</Badge> : <Badge tone="idle">Awaiting confirmation</Badge>),
      sortValue: (s) => (s.confirmed ? 1 : 0),
      hideable: true,
    },
    { id: "created", header: "Subscribed", cell: (s) => <RelativeTime date={s.createdAt} />, sortValue: (s) => s.createdAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (s) => <IconButton label={`Remove ${s.email}`} icon={<Trash2 />} variant="ghost" size="sm" onClick={() => setRemove(s)} />,
    },
  ];
  return (
    <>
      <DataTable
        title="Email subscribers"
        description={`${page.subscribers} confirmed. Unconfirmed sign-ups are deleted after 7 days.`}
        label="Email subscribers"
        rows={res.data?.subscribers ?? []}
        columns={columns}
        getRowId={(s) => s.id}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        pageSize={50}
        empty={{ title: "No subscribers yet", description: page.subscriptions ? "Visitors subscribe on the public page." : "Subscriptions are turned off for this page." }}
      />
      <ConfirmDialog
        open={remove !== null}
        onOpenChange={(o) => !o && setRemove(null)}
        title={`Remove ${remove?.email ?? "subscriber"}?`}
        description="They get no more emails from this page. They can subscribe again."
        confirmLabel="Remove subscriber"
        onConfirm={async () => {
          if (!remove) return;
          await api(`${u.apiBase}/status-pages/${page.id}/subscribers/${remove.id}`, { method: "DELETE" });
          setRemove(null);
          res.reload();
          onChange();
        }}
      />
    </>
  );
}
