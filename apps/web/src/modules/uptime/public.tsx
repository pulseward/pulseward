// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Link, useLocation, useParams, useSearchParams } from "react-router";
import { Rss } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Timeline } from "@a31labs/rax/timeline";
import { Badge } from "@a31labs/rax/badge";
import { EmptyState } from "@a31labs/rax/empty-state";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ThemeToggle } from "@a31labs/rax/theme-toggle";
import { api, ApiError } from "@/kernel/api";
import { LoadError, useAction, useCursorList } from "@/kernel/data";
import { fmtDateTime } from "@/kernel/format";
import { hostedPage } from "@/kernel/hosted";
import { fmtPct, StatusBadge, textLink, UptimeBars } from "./lib";
import type { Post, PostPage, PublicPage } from "./types";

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
          time: fmtDateTime(u.createdAt),
          description: <span className="whitespace-pre-wrap">{u.body}</span>,
          tone: UPDATE_TONE[u.status],
        }))}
      />
    </article>
  );
}

/** The status page itself, for /status/:slug and the dashboard preview. Shows only public data. historyHref links the incident history. */
export function StatusPageView({ page, historyHref }: { page: PublicPage; historyHref?: string }) {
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
          {fmtDateTime(m.startsAt)} – {m.endsAt ? fmtDateTime(m.endsAt) : "until further notice"}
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
      {historyHref && (
        <Link to={historyHref} className={`${textLink} self-start text-sm pointer-coarse:py-2`}>
          {past.length > 0 ? "All past incidents" : "Past incidents"}
        </Link>
      )}
      {page.footer && <footer className="border-t border-line pt-4 text-sm whitespace-pre-wrap text-ink-2">{page.footer}</footer>}
    </div>
  );
}

const publicApi = "/api/v1/uptime/public";

/** "Get updates by email": double opt-in, the server answers the same whether the address is known. */
function Subscribe({ slug }: { slug: string }) {
  const [email, setEmail] = useState("");
  const [done, setDone] = useState(false);
  const act = useAction();
  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    await act.run(async () => {
      await api(`${publicApi}/status-pages/${slug}/subscribe`, { method: "POST", body: { email } });
      setDone(true);
    });
  };
  return (
    <Panel title="Get updates by email" description="Incident updates and status changes of this page. Every email has an unsubscribe link.">
      {done ? (
        <Alert tone="ok" title="Check your inbox">
          Confirm the subscription with the link we sent to {email}.
        </Alert>
      ) : (
        <form onSubmit={(ev) => void submit(ev)} noValidate className="flex flex-col gap-3 sm:flex-row sm:items-end">
          <Field label="Email" error={act.field("email") ?? act.message} className="flex-1">
            <Input type="email" autoComplete="email" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="you@example.com" />
          </Field>
          <Button type="submit" variant="primary" loading={act.busy}>
            Subscribe
          </Button>
        </form>
      )}
    </Panel>
  );
}

/** ?confirm=<token> (confirmed on arrival) and ?unsubscribe=<token> (one click) from subscriber emails. */
function SubscriptionLink() {
  const [params] = useSearchParams();
  const confirm = params.get("confirm");
  const unsubscribe = params.get("unsubscribe");
  const [result, setResult] = useState<{ tone: "ok" | "danger"; text: string } | null>(null);
  const act = useAction();
  const call = (kind: "confirm" | "unsubscribe", token: string) =>
    act.run(async () => {
      try {
        await api(`${publicApi}/status-subscriptions/${kind}`, { method: "POST", body: { token } });
        setResult({ tone: "ok", text: kind === "confirm" ? "Subscription confirmed. You will get an email when something changes." : "You are unsubscribed. No more emails from this page." });
      } catch (e) {
        setResult({ tone: "danger", text: (e as Error).message });
      }
    });
  useEffect(() => {
    if (confirm) void call("confirm", confirm);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per link
  }, [confirm]);
  if (result) return <Alert tone={result.tone}>{result.text}</Alert>;
  if (unsubscribe)
    return (
      <Alert tone="info" title="Unsubscribe from this page's emails?">
        <Button className="mt-2" size="sm" loading={act.busy} onClick={() => void call("unsubscribe", unsubscribe)}>
          Unsubscribe
        </Button>
      </Alert>
    );
  return null;
}

/** The page's slug: from the URL, or on its custom domain from the server's page meta. */
function usePublicSlug() {
  const slug = useParams().slug ?? hostedPage?.split("/").pop() ?? "";
  return { slug, valid: /^[a-z0-9-]{3,60}$/.test(slug) };
}

function PublicFrame({ children }: { children: ReactNode }) {
  return (
    <div className="min-h-screen bg-bg">
      <main className="mx-auto flex max-w-3xl flex-col gap-6 px-4 py-8 sm:py-12">
        <div className="flex justify-end">
          <ThemeToggle />
        </div>
        {children}
        <footer className="text-center text-sm text-ink-2">Powered by Pulseward</footer>
      </main>
    </div>
  );
}

const notFound = (
  <Panel>
    <EmptyState title="Status page not found" description="Check the address, or the page is not published." />
  </Panel>
);
// Only a 404 means the page does not exist: during an outage a visitor must not read "not found".
const isNotFound = (e: unknown) => e instanceof ApiError && e.status === 404;

// What a visitor of a page that is not public must do first (the server's access.go).
const LOCKED = ["password_required", "sign_in_required", "two_factor_required", "sign_in_method_required"];
const lockOf = (e: unknown) => (e instanceof ApiError && LOCKED.includes(e.code) ? e : null);

/** In place of a page the visitor may not see yet: its password form, or the way to sign in. */
function Locked({ slug, reason, onUnlocked }: { slug: string; reason: ApiError; onUnlocked: () => void }) {
  const { pathname } = useLocation();
  const [password, setPassword] = useState("");
  const act = useAction();
  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    await act.run(async () => {
      await api(`${publicApi}/status-pages/${slug}/unlock`, { method: "POST", body: { password } });
      onUnlocked();
    });
  };
  if (reason.code !== "password_required")
    return (
      <Panel title="Members only">
        <div className="flex flex-col items-start gap-4">
          <p className="m-0">{reason.message}</p>
          <ButtonLink href={`/login?redirect=${encodeURIComponent(pathname)}`} variant="primary">
            Sign in
          </ButtonLink>
        </div>
      </Panel>
    );
  return (
    <Panel title="Password required" description="Enter the password of this status page. This browser remembers it for 30 days.">
      <form onSubmit={(ev) => void submit(ev)} noValidate className="flex flex-col gap-3 sm:flex-row sm:items-end">
        <Field label="Password" error={act.field("password") ?? act.message} className="flex-1">
          <Input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        <Button type="submit" variant="primary" loading={act.busy}>
          Show page
        </Button>
      </form>
    </Panel>
  );
}

/** Public incident history (archive) of a status page: /status/:slug/history, or /history on its custom domain. */
export function PublicHistoryPage() {
  const { slug, valid } = usePublicSlug();
  const list = useCursorList<Post>(valid ? `${publicApi}/status-pages/${slug}/history` : null, "posts", { next: "nextCursor", param: "before" });
  const head = list.data as PostPage | undefined;
  const locked = lockOf(list.error);
  useEffect(() => {
    if (head?.title) document.title = `Incident history - ${head.title}`;
  }, [head?.title]);
  return (
    <PublicFrame>
      {!valid || isNotFound(list.error) ? (
        notFound
      ) : locked ? (
        <Locked slug={slug} reason={locked} onUnlocked={list.reload} />
      ) : list.error && !head ? (
        <LoadError title="Could not load the incident history" error={list.error} retry={list.reload} />
      ) : !head ? (
        <Skeleton width="100%" className="h-64" />
      ) : (
        <>
          <header className="flex items-center gap-3">
            {head.logoUrl && <img src={head.logoUrl} alt="" referrerPolicy="no-referrer" className="h-10 w-auto max-w-40 object-contain" />}
            <h1 className="m-0 min-w-0 flex-1 text-2xl font-bold break-words">{head.title}</h1>
          </header>
          <Link to=".." className={`${textLink} self-start text-sm pointer-coarse:py-2`}>
            Back to the current status
          </Link>
          <Panel title="Incident history" description="Every incident and announcement, newest first.">
            {list.rows.length === 0 ? (
              <EmptyState title="No incidents" description="Nothing has been posted on this page yet." />
            ) : (
              <div className="flex flex-col gap-6">
                {list.rows.map((p) => (
                  <PostView key={p.id} post={p} />
                ))}
              </div>
            )}
          </Panel>
          {list.moreError && <Alert tone="danger">{list.moreError}</Alert>}
          {list.next && (
            <Button className="self-start" onClick={() => void list.loadMore()} loading={list.loadingMore}>
              Show older incidents
            </Button>
          )}
        </>
      )}
    </PublicFrame>
  );
}

/** Public, unauthenticated /status/:slug, or "/" on the page's custom domain. Refreshes every minute. */
export function PublicStatusPage() {
  const { slug, valid } = usePublicSlug();
  const [page, setPage] = useState<PublicPage | null>(null);
  const [error, setError] = useState<Error | null>(null);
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
      (e: Error) => !ac.signal.aborted && setError(e),
    );
    const t = setTimeout(() => setN((x) => x + 1), 60_000);
    return () => {
      ac.abort();
      clearTimeout(t);
    };
  }, [slug, valid, n]);
  const locked = lockOf(error);
  return (
    <PublicFrame>
      <SubscriptionLink />
      {locked ? (
        <Locked slug={slug} reason={locked} onUnlocked={() => setN((x) => x + 1)} />
      ) : page && !isNotFound(error) ? (
        <>
          {error && <Alert tone="warn">Could not refresh this page, retrying every minute. The status below may be out of date.</Alert>}
          <StatusPageView page={page} historyHref="history" />
          {page.subscribe && <Subscribe slug={slug} />}
          {!page.private && (
            <a href={`${publicApi}/status-pages/${slug}/feed.atom`} className="inline-flex items-center gap-1 self-start text-sm text-ink-2 hover:underline pointer-coarse:py-2">
              <Rss aria-hidden size={14} /> Atom feed of incidents
            </a>
          )}
        </>
      ) : !valid || isNotFound(error) ? (
        notFound
      ) : error ? (
        <Alert tone="warn" title="Could not load this status page, retrying every minute">
          {error.message}
        </Alert>
      ) : (
        <Skeleton width="100%" className="h-64" />
      )}
    </PublicFrame>
  );
}
