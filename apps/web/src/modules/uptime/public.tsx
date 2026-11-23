import { useEffect, useState } from "react";
import { useParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Timeline } from "@a31labs/rax/timeline";
import { Badge } from "@a31labs/rax/badge";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api } from "@/kernel/api";
import { fmtPct, StatusBadge, UptimeBars } from "./lib";
import type { Post, PublicPage } from "./types";

const OVERALL: Record<PublicPage["status"], { tone: "ok" | "warn" | "danger" | "info"; text: string }> = {
  operational: { tone: "ok", text: "All systems operational" },
  degraded: { tone: "warn", text: "Degraded performance" },
  partial_outage: { tone: "danger", text: "Partial outage" },
  major_outage: { tone: "danger", text: "Major outage" },
  maintenance: { tone: "info", text: "Scheduled maintenance in progress" },
};
const IMPACT: Record<Post["impact"], { tone: "neutral" | "warn" | "danger" | "info"; label: string }> = {
  none: { tone: "neutral", label: "Announcement" },
  minor: { tone: "warn", label: "Minor" },
  major: { tone: "danger", label: "Major" },
  maintenance: { tone: "info", label: "Maintenance" },
};
const UPDATE_LABEL: Record<string, string> = { investigating: "Investigating", identified: "Identified", monitoring: "Monitoring", resolved: "Resolved", update: "Update" };
const when = (iso: string) => new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

// The update's stage as a timeline dot: open stages warn, the last one is ok.
const UPDATE_TONE: Record<string, "danger" | "warn" | "info" | "ok" | "neutral"> = { investigating: "danger", identified: "warn", monitoring: "info", resolved: "ok", update: "neutral" };

export function PostView({ post }: { post: Post }) {
  return (
    <article className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="m-0 text-base font-semibold">{post.title}</h3>
        <Badge tone={IMPACT[post.impact].tone}>{IMPACT[post.impact].label}</Badge>
        {post.resolvedAt && <Badge tone="ok">Resolved</Badge>}
      </div>
      <Timeline
        items={[...post.updates].reverse().map((u, i) => ({
          id: String(i),
          title: UPDATE_LABEL[u.status],
          time: when(u.createdAt),
          description: <span className="whitespace-pre-wrap">{u.body}</span>,
          tone: UPDATE_TONE[u.status],
        }))}
      />
    </article>
  );
}

/** The status page itself, for /status/:slug and the dashboard preview. Shows only public data. */
export function StatusPageView({ page }: { page: PublicPage }) {
  const overall = OVERALL[page.status];
  const open = page.posts.filter((p) => !p.resolvedAt);
  const past = page.posts.filter((p) => p.resolvedAt);
  return (
    <div className="flex flex-col gap-6">
      <header className="flex items-center gap-3">
        {page.logoUrl && <img src={page.logoUrl} alt="" referrerPolicy="no-referrer" className="h-10 w-auto max-w-40 object-contain" />}
        <h1 className="m-0 min-w-0 flex-1 text-2xl font-bold break-words">{page.title}</h1>
      </header>
      {page.description && <p className="m-0 whitespace-pre-wrap text-ink-2">{page.description}</p>}
      <Alert tone={overall.tone} title={overall.text}>
        Updated <RelativeTime date={page.generatedAt} />
      </Alert>
      {page.maintenance.map((m, i) => (
        <Alert key={i} tone="info" title={m.title || "Scheduled maintenance"}>
          {when(m.startsAt)} – {m.endsAt ? when(m.endsAt) : "until further notice"}
          {m.monitors.length > 0 && `: ${m.monitors.join(", ")}`}
        </Alert>
      ))}
      {open.length > 0 && (
        <Panel title="Current incidents">
          <div className="flex flex-col gap-6">
            {open.map((p) => (
              <PostView key={p.id} post={p} />
            ))}
          </div>
        </Panel>
      )}
      {page.groups.length === 0 && <EmptyState title="Nothing to show yet" description="No services are listed on this page." />}
      {page.groups.map((g, gi) => (
        <Panel key={gi} title={g.name || "Services"}>
          <ul className="m-0 flex list-none flex-col gap-5 p-0">
            {g.monitors.map((m, mi) => (
              <li key={mi} className="flex flex-col gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="min-w-0 basis-full font-semibold break-words sm:basis-0 sm:flex-1">{m.name}</span>
                  {m.certDays !== undefined && (
                    <span className="text-sm text-ink-2 tabular-nums">{m.certDays < 0 ? "certificate expired" : `certificate ${m.certDays} days`}</span>
                  )}
                  <span className="text-sm text-ink-2 tabular-nums">{fmtPct(m.uptime90)} uptime</span>
                  <StatusBadge status={m.status} />
                </div>
                <UptimeBars days={m.days} label={`${m.name}, last 90 days`} />
                <div className="flex justify-between text-sm text-ink-2">
                  <span>90 days ago</span>
                  <span>Today</span>
                </div>
              </li>
            ))}
          </ul>
        </Panel>
      ))}
      {past.length > 0 && (
        <Panel title="Past incidents" description="The last 14 days.">
          <div className="flex flex-col gap-6">
            {past.map((p) => (
              <PostView key={p.id} post={p} />
            ))}
          </div>
        </Panel>
      )}
      {page.footer && <footer className="border-t border-line pt-4 text-sm whitespace-pre-wrap text-ink-2">{page.footer}</footer>}
    </div>
  );
}

/** Public, unauthenticated /status/:slug. Refreshes every minute. */
export function PublicStatusPage() {
  const slug = useParams().slug ?? "";
  const valid = /^[a-z0-9-]{3,60}$/.test(slug);
  const [page, setPage] = useState<PublicPage | null>(null);
  const [error, setError] = useState<string | null>(valid ? null : "Not found");
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!valid) return;
    const ac = new AbortController();
    api<PublicPage>(`/api/v1/uptime/public/status-pages/${slug}`, { signal: ac.signal }).then(
      (p) => {
        setPage(p);
        setError(null);
        document.title = p.title;
      },
      (e: Error) => !ac.signal.aborted && setError(e.message),
    );
    const t = setTimeout(() => setN((x) => x + 1), 60_000);
    return () => {
      ac.abort();
      clearTimeout(t);
    };
  }, [slug, valid, n]);
  return (
    <div className="min-h-screen bg-bg">
      <main className="mx-auto flex max-w-3xl flex-col gap-6 px-4 py-8 sm:py-12">
        <div className="flex justify-end">
          <ThemeToggle />
        </div>
        {page ? (
          <StatusPageView page={page} />
        ) : error ? (
          <Panel>
            <EmptyState title="Status page not found" description="Check the address, or the page is not published." />
          </Panel>
        ) : (
          <Skeleton width="100%" className="h-64" />
        )}
        <footer className="text-center text-sm text-ink-2">Powered by Pulseward</footer>
      </main>
    </div>
  );
}
