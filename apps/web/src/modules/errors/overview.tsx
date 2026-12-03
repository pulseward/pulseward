// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate } from "react-router";
import { Activity, Bug, CircleAlert, Flame, Sparkles } from "lucide-react";
import { ButtonLink } from "@a31labs/rax/button";
import { DataTable } from "@a31labs/rax/data-table";
import { SetupOverlay } from "@/kernel/setup-guide";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { overviewMarkdown } from "./ai";
import { EventsChart, fmt, LoadError, shortId, useApi, useErrors } from "./lib";
import { issueColumns } from "./issues";
import type { Overview } from "./types";

export function OverviewPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const res = useApi<Overview>(e.api("/overview"));
  const d = res.data;
  const stat = (n: number | undefined, to: string) => (n === undefined ? { value: "–" } : { value: fmt(n), href: to });
  const noData = d && !d.setUp;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={<Bug />}
        title="Overview"
        actions={
          <>
            <AiActions org={e.org.slug} prompt="analyze" />
            {d && <CopyForAI getText={() => overviewMarkdown(e.scopeName, e.environment, d)} />}
          </>
        }
      />
      {res.error && (
        <LoadError title="Could not load the overview" error={res.error} retry={res.reload} />
      )}
      {!res.error && (
        <SetupOverlay
          active={!!noData}
          className="flex flex-col gap-6"
          href={e.href("/connect")}
          prompt={async () => (await import("./connect")).integrationPrompt(window.location.origin)}
          title="No errors yet"
          description="Pulseward speaks the Sentry protocol: your app keeps the official Sentry SDK, only its DSN points here."
        >
          <StatGrid separate>
            <Stat label="Unresolved issues" {...stat(d?.unresolved, e.href("/issues"))} hint="need attention" icon={<CircleAlert />} iconTone="danger" />
            <Stat label="New issues" {...stat(d?.newIssues24h, e.href("/issues", { status: "all", sort: "firstSeen", q: "age:-24h" }))} hint="last 24 hours" icon={<Sparkles />} iconTone="warn" />
            <Stat label="Events" {...stat(d?.events24h, e.href("/events"))} hint="last 24 hours, opens the newest events" icon={<Activity />} />
          </StatGrid>
          <Panel icon={<Activity />} title="Events, last 24 hours">
            <EventsChart buckets={d?.hourly} unit="hour" label="Events, last 24 hours" />
          </Panel>
          <DataTable
            label="Top issues"
            icon={<Flame />}
            iconTone="danger"
            title="Top issues"
            description="Unresolved issues with the most events in the last 24 hours."
            actions={
              <ButtonLink href={e.href("/issues")} variant="ghost" size="sm">
                All issues
              </ButtonLink>
            }
            rows={d?.topIssues ?? []}
            columns={issueColumns}
            getRowId={(i) => i.id}
            state={res.state}
            pageSize={1000}
            rowHref={(i) => e.href(`/issues/${shortId(i.project, i.number)}`)}
            onRowNavigate={(h) => navigate(h)}
            empty={{ title: "No unresolved issues", description: "Nothing needs attention right now." }}
          />
        </SetupOverlay>
      )}
    </div>
  );
}
