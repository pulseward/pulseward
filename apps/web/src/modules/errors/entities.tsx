import { Link, useNavigate } from "react-router";
import { ButtonLink } from "@/kernel/button-link";
import { CircleAlert, List } from "lucide-react";
import { DataTable } from "@a31labs/rax/data-table";
import { api, orgPath } from "@/kernel/api";
import { entityMarkdown } from "./ai";
import { issueColumns } from "./issues";
import { eventColumns } from "./lists";
import { searchTerm, shortId, useApi, useErrors } from "./lib";
import type { Issue, ProjectEvent } from "./types";

// Sections of the core entity pages (ModuleDef.entities): the issues and recent events of one IP or user.

type Filter = { issues: string; events: Record<string, string> };

const ipFilter = (ip: string): Filter => ({ issues: searchTerm("ip", ip), events: { ip } });
// Issues match the SDK's user.email or user.id; events any of id, email and username.
const userFilter = (user: string): Filter => ({ issues: searchTerm(user.includes("@") ? "user.email" : "user.id", user), events: { user } });

function Section({ f, what }: { f: Filter; what: string }) {
  const e = useErrors();
  const navigate = useNavigate();
  const issuesQ = { status: "all", q: f.issues };
  const issues = useApi<{ issues: Issue[] }>(e.api("/issues", { ...issuesQ, limit: "10" }));
  const events = useApi<{ events: ProjectEvent[] }>(e.api("/events", { ...f.events, limit: "10" }));
  return (
    <>
      <DataTable
        label={`Issues of this ${what}`}
        icon={<CircleAlert />}
        iconTone="danger"
        title="Issues"
        description={`Issues with events of this ${what}, most recent first.`}
        actions={<ButtonLink to={e.href("/issues", issuesQ)} variant="ghost" size="sm">All issues</ButtonLink>}
        rows={issues.data?.issues ?? []}
        columns={issueColumns}
        getRowId={(i) => i.id}
        state={issues.state}
        error={issues.error?.message}
        onRetry={issues.reload}
        pageSize={1000}
        rowHref={(i) => e.href(`/issues/${shortId(i.project, i.number)}`)}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No issues", description: `No error event names this ${what}.` }}
      />
      <DataTable
        label={`Recent error events of this ${what}`}
        icon={<List />}
        title="Recent events"
        actions={<ButtonLink to={e.href("/events", f.events)} variant="ghost" size="sm">All events</ButtonLink>}
        rows={events.data?.events ?? []}
        columns={eventColumns(e)}
        getRowId={(ev) => ev.eventId}
        state={events.state}
        error={events.error?.message}
        onRetry={events.reload}
        pageSize={1000}
        rowHref={(ev) => e.href(`/issues/${shortId(ev.project, ev.issueNumber)}`, { event: ev.eventId })}
        onRowNavigate={(h) => navigate(h)}
        empty={{ title: "No events", description: `No error event names this ${what}.` }}
      />
    </>
  );
}

export const IpSection = ({ value }: { value: string }) => <Section f={ipFilter(value)} what="IP" />;
export const UserSection = ({ value }: { value: string }) => <Section f={userFilter(value)} what="user" />;

async function markdown(f: Filter, what: string, ctx: { org: string; project: string | null; environment: string | null }) {
  const q = (p: Record<string, string>) => {
    const s = new URLSearchParams({ ...p, limit: "25" });
    if (ctx.project) s.set("project", ctx.project);
    if (ctx.environment) s.set("env", ctx.environment);
    return s.toString();
  };
  const base = `${orgPath(ctx.org)}/errors`;
  const [issues, events] = await Promise.all([
    api<{ issues: Issue[] }>(`${base}/issues?${q({ status: "all", q: f.issues })}`),
    api<{ events: ProjectEvent[] }>(`${base}/events?${q(f.events)}`),
  ]);
  return entityMarkdown(what, issues.issues, events.events);
}

export const ipMarkdown = (ctx: { org: string; project: string | null; environment: string | null; value: string }) => markdown(ipFilter(ctx.value), `IP ${ctx.value}`, ctx);
export const userMarkdown = (ctx: { org: string; project: string | null; environment: string | null; value: string }) => markdown(userFilter(ctx.value), `user ${ctx.value}`, ctx);
