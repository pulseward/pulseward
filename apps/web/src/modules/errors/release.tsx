// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { Activity, CircleAlert, Clock, FileCode, FolderKanban, GitCommitHorizontal, HeartPulse, History, Layers, Rocket, Sparkles, Tag } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { BarList } from "@a31labs/rax/bar-list";
import { ButtonLink } from "@a31labs/rax/button";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Spinner } from "@a31labs/rax/spinner";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { api, ApiError, projectPath } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { crashFree, releaseMarkdown } from "./ai";
import { OpenLink } from "@/kernel/entity-link";
import { issueColumns } from "./issues";
import { EventsChart, fmt, LoadError, searchTerm, shortId, textLink, useApi, useErrors } from "./lib";
import type { ArtifactBundle, Commit, Deploy, Issue, Release, ReleaseDetail, SourceMaps } from "./types";

const bytes = (n: number) => (n < 1024 ** 2 ? `${(n / 1024).toFixed(1)} KiB` : `${(n / 1024 ** 2).toFixed(1)} MiB`);

/** /errors/releases/<version>: one release across the projects in view. */
export function ReleasePage() {
  const e = useErrors();
  const navigate = useNavigate();
  const version = useParams().version ?? "";
  const res = useApi<ReleaseDetail>(version && e.api(`/releases/${encodeURIComponent(version)}`));
  const newIssuesQ = { status: "all", q: searchTerm("firstRelease", version), sort: "firstSeen" };
  const issues = useApi<{ issues: Issue[] }>(version && e.api("/issues", { ...newIssuesQ, limit: "25" }));
  const crumbs = [{ label: "Releases", href: e.href("/releases") }, { label: version }];

  if (res.error instanceof ApiError && res.error.status === 404)
    return (
      <div className="flex flex-col gap-6">
        <PageHeader icon={<Tag />} title={`Release ${version}`} breadcrumbs={crumbs} />
        <Panel>
          <EmptyState
            title="Release not found"
            description="No project in view has this release: no event carries it and it was not created with sentry-cli."
            action={<ButtonLink href={e.href("/releases")} variant="primary">Back to releases</ButtonLink>}
          />
        </Panel>
      </div>
    );
  if (res.error)
    return (
      <LoadError title="Could not load the release" error={res.error} retry={res.reload} />
    );
  const d = res.data;
  if (!d)
    return (
      <div className="grid place-items-center py-16">
        <Spinner />
      </div>
    );

  const events = d.releases.reduce((s, r) => s + r.eventCount, 0);
  const newIssues = d.releases.reduce((s, r) => s + r.newIssues, 0);
  const health = { sessions: d.releases.reduce((s, r) => s + r.sessions, 0), crashedSessions: d.releases.reduce((s, r) => s + r.crashedSessions, 0) };
  const first = d.releases.map((r) => r.firstSeen).sort()[0]!;
  const last = d.releases.map((r) => r.lastSeen).sort().at(-1)!;
  const released = d.releases.map((r) => r.dateReleased).filter((t) => t !== null).sort()[0];
  const projects: Column<Release>[] = [
    { id: "project", header: "Project", cell: (r) => <Link to={e.href(`/releases/${encodeURIComponent(version)}`, { project: r.project })} className={textLink}>{r.project}</Link>, sortValue: (r) => r.project },
    { id: "events", header: "Events", numeric: true, cell: (r) => <Link to={e.href("/events", { release: version, project: r.project })} className={textLink}>{fmt(r.eventCount)}</Link>, sortValue: (r) => r.eventCount, firstSort: "desc", hideable: true },
    { id: "newIssues", header: "New issues", numeric: true, cell: (r) => <Link to={e.href("/issues", { ...newIssuesQ, project: r.project })} className={textLink}>{fmt(r.newIssues)}</Link>, sortValue: (r) => r.newIssues, firstSort: "desc", hideable: true },
    { id: "crashFree", header: "Crash-free", numeric: true, cell: (r) => crashFree(r) || "-", sortValue: (r) => (r.sessions ? 1 - r.crashedSessions / r.sessions : 2), hideable: true },
    { id: "firstSeen", header: "First seen", cell: (r) => <RelativeTime date={r.firstSeen} />, sortValue: (r) => r.firstSeen, firstSort: "desc", hideable: true },
    { id: "lastSeen", header: "Last seen", cell: (r) => <RelativeTime date={r.lastSeen} />, sortValue: (r) => r.lastSeen, firstSort: "desc", hideable: true },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Tag />}
        title={`Release ${version}`}
        breadcrumbs={crumbs}
        actions={
          <>
            <AiActions org={e.org.slug} prompt="analyze" />
            <CopyForAI getText={() => releaseMarkdown(version, e.environment, d, issues.data?.issues ?? [])} />
          </>
        }
      />
      <p className="m-0 text-ink-2">
        Version <Copyable value={version} what="release" mono />
        {released && (
          <>
            {" "}· released <RelativeTime date={released} />
          </>
        )}
      </p>
      <StatGrid separate>
        <Stat label="Events" value={fmt(events)} href={e.href("/events", { release: version })} hint="all environments" icon={<Activity />} />
        <Stat label="New issues" value={fmt(newIssues)} href={e.href("/issues", newIssuesQ)} hint="first seen here" icon={<Sparkles />} iconTone="warn" />
        {health.sessions > 0 && (
          <Stat label="Crash-free sessions" value={crashFree(health)} hint={`${fmt(health.crashedSessions)} of ${fmt(health.sessions)} crashed`} icon={<HeartPulse />} iconTone="neutral" />
        )}
        <Stat label="First seen" value={<RelativeTime date={first} />} icon={<History />} iconTone="neutral" />
        <Stat label="Last seen" value={<RelativeTime date={last} />} icon={<Clock />} iconTone="neutral" />
      </StatGrid>
      <div className="grid min-w-0 gap-6 lg:grid-cols-3">
        <div className="flex min-w-0 flex-col gap-6 lg:col-span-2">
          <Panel icon={<Activity />} title="Events, last 30 days">
            <EventsChart buckets={d.daily} unit="day" label={`Events of release ${version}, last 30 days`} />
          </Panel>
          <DataTable
            label="Issues new in this release"
            icon={<CircleAlert />}
            iconTone="danger"
            title="Issues new in this release"
            description="First seen in this release, newest first."
            actions={<ButtonLink href={e.href("/issues", newIssuesQ)} variant="ghost" size="sm">All new issues</ButtonLink>}
            rows={issues.data?.issues ?? []}
            columns={issueColumns}
            getRowId={(i) => i.id}
            state={issues.state}
            error={issues.error?.message}
            onRetry={issues.reload}
            pageSize={1000}
            rowHref={(i) => e.href(`/issues/${shortId(i.project, i.number)}`)}
            onRowNavigate={(h) => navigate(h)}
            empty={{ title: "No new issues", description: "Every error of this release was already known before it." }}
          />
        </div>
        <div className="flex min-w-0 flex-col gap-6">
          <Panel icon={<Layers />} title="Environments">
            <BarList
              label="Events per environment"
              empty={{ title: "No environment reported" }}
              items={d.environments.map((x) => ({ label: x.name || "(none)", value: x.eventCount, href: x.name ? e.href("/events", { release: version, env: x.name }) : undefined }))}
            />
          </Panel>
          {d.releases.length > 1 && (
            <DataTable label="Projects" icon={<FolderKanban />} title="Projects" rows={d.releases} columns={projects} getRowId={(r) => r.project} pageSize={1000} />
          )}
          <DeploysPanel deploys={d.deploys} version={version} />
          <CommitsPanel commits={d.commits} />
          <ReleaseSourceMaps version={version} projects={d.releases.map((r) => r.project)} />
        </div>
      </div>
    </div>
  );
}

/** Deploys reported with `sentry-cli releases deploys <version> new -e <env>`, newest first. */
function DeploysPanel({ deploys, version }: { deploys: Deploy[]; version: string }) {
  const e = useErrors();
  return (
    <Panel icon={<Rocket />} title="Deploys">
      {deploys.length === 0 ? (
        <p className="m-0 text-ink-2">
          None reported. Report one from your deploy step with <code>sentry-cli releases deploys {version} new -e production</code>.
        </p>
      ) : (
        <ul className="m-0 flex list-none flex-col gap-3 p-0">
          {deploys.map((d) => (
            <li key={d.id} className="flex min-w-0 flex-col gap-1">
              <span className="flex flex-wrap items-baseline gap-x-2 text-sm">
                <Link to={e.href("/events", { release: version, env: d.environment, project: d.project })} className={`font-semibold ${textLink}`} title="Events of this release in the environment">
                  {d.environment}
                </Link>
                <RelativeTime date={d.dateFinished} />
              </span>
              <span className="text-sm break-all text-ink-2">
                {[d.project, d.name].filter(Boolean).join(" · ")}
                {d.url && (
                  <>
                    {" · "}
                    <Copyable value={d.url} what="deploy URL" />
                    <OpenLink url={d.url} what="the deploy URL" />
                  </>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
    </Panel>
  );
}

/** Commits set with `sentry-cli releases set-commits`, as sent (newest first). */
function CommitsPanel({ commits }: { commits: Commit[] }) {
  if (!commits.length) return null;
  return (
    <Panel icon={<GitCommitHorizontal />} title="Commits" description={`${fmt(commits.length)} ${commits.length === 1 ? "commit" : "commits"} in this release.`}>
      <ul className="m-0 flex list-none flex-col gap-3 p-0">
        {commits.map((c) => (
          <li key={`${c.project}-${c.id}`} className="flex min-w-0 flex-col gap-1">
            <span className="truncate text-sm font-semibold" title={c.message}>
              {c.message.split("\n")[0] || "(no message)"}
            </span>
            <span className="flex flex-wrap items-baseline gap-x-2 text-sm text-ink-2">
              <Copyable value={c.id} what="commit" mono display={<span>{c.id.slice(0, 12)}</span>} />
              {[c.author, c.repository].filter(Boolean).join(" · ")}
              {c.timestamp && <RelativeTime date={c.timestamp} />}
            </span>
          </li>
        ))}
      </ul>
    </Panel>
  );
}

/** Source map bundles uploaded for the release, in the projects where the user may see them (errors.settings.manage). */
function ReleaseSourceMaps({ version, projects }: { version: string; projects: string[] }) {
  const e = useErrors();
  const { canIn } = e;
  const allowed = projects.filter((p) => canIn(p, "errors.settings.manage"));
  const key = allowed.join(",");
  const [state, setState] = useState<{ key: string; rows?: (ArtifactBundle & { project: string })[]; error?: string }>();
  useEffect(() => {
    if (!key) return;
    const ac = new AbortController();
    Promise.all(
      key.split(",").map((p) =>
        api<SourceMaps>(`${projectPath(e.org.slug, p)}/errors/sourcemaps`, { signal: ac.signal }).then((r) => r.bundles.filter((b) => b.release === version).map((b) => ({ ...b, project: p }))),
      ),
    ).then(
      (lists) => setState({ key, rows: lists.flat() }),
      (err: Error) => !ac.signal.aborted && setState({ key, error: err.message }),
    );
    return () => ac.abort();
  }, [key, version, e.org.slug]);
  if (!allowed.length) return null;
  const s = state?.key === key ? state : undefined;
  return (
    <Panel icon={<FileCode />} title="Source maps" description="Bundles uploaded for this release.">
      {s?.error ? (
        <Alert tone="danger">{s.error}</Alert>
      ) : !s?.rows ? (
        <Spinner />
      ) : s.rows.length === 0 ? (
        <p className="m-0 text-ink-2">
          None uploaded for this release. Stack traces of minified code stay minified.{" "}
          {allowed.length === 1 && (
            <Link to={e.href("/sourcemaps", { project: allowed[0] })} className={textLink}>
              How to upload
            </Link>
          )}
        </p>
      ) : (
        <ul className="m-0 flex list-none flex-col gap-3 p-0">
          {s.rows.map((b) => (
            <li key={b.id} className="flex min-w-0 flex-col gap-1">
              <span className="flex flex-wrap items-baseline gap-x-2 text-sm">
                <Link to={e.href("/sourcemaps", { project: b.project })} className={`font-semibold ${textLink}`}>
                  {b.project}
                </Link>
                <RelativeTime date={b.createdAt} />
              </span>
              <span className="text-sm text-ink-2">
                {fmt(b.files)} files, {fmt(b.sourceMaps)} source maps, {bytes(b.size)}
                {b.dist && ` · dist ${b.dist}`}
              </span>
            </li>
          ))}
        </ul>
      )}
    </Panel>
  );
}
