import { Link, useNavigate } from "react-router";
import { Activity, Bug, CircleAlert, Flame, Sparkles } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { DataTable } from "@a31labs/rax/data-table";
import { EmptyState } from "@a31labs/rax/empty-state";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Stat, StatGrid } from "@a31labs/rax/stat";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { overviewMarkdown } from "./ai";
import { EventsChart, fmt, linkButton, shortId, textLink, useApi, useErrors } from "./lib";
import { issueColumns } from "./issues";
import type { Overview } from "./types";

export function OverviewPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const res = useApi<Overview>(e.api("/overview"));
  const d = res.data;
  const stat = (n: number | undefined, to: string) => (n === undefined ? "–" : <Link to={to} className={textLink}>{fmt(n)}</Link>);
  const noData = d && d.unresolved === 0 && d.events24h === 0 && d.topIssues.length === 0;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Bug />} title="Overview" actions={d && <CopyForAI getText={() => overviewMarkdown(e.scopeName, e.environment, d)} />} />
      {res.error && (
        <Alert tone="danger" title="Could not load the overview">
          {res.error.message}{" "}
          <Button size="sm" onClick={res.reload}>
            Retry
          </Button>
        </Alert>
      )}
      {noData ? (
        <Panel>
          <EmptyState
            title="No errors yet"
            description={
              e.can("errors.settings.manage")
                ? "Point your app's Sentry SDK at Pulseward and errors show up here."
                : "Ask an admin of this project to connect your app's Sentry SDK to Pulseward."
            }
            action={
              e.can("errors.settings.manage") && (
                <Link to={e.href("/settings")} className={linkButton.primary}>
                  Connect your app
                </Link>
              )
            }
          />
        </Panel>
      ) : (
        !res.error && (
          <>
            <StatGrid separate>
              <Stat label="Unresolved issues" value={stat(d?.unresolved, e.href("/issues"))} hint="need attention" icon={<CircleAlert />} iconTone="danger" />
              <Stat label="New issues" value={stat(d?.newIssues24h, e.href("/issues", { status: "all", sort: "firstSeen", q: "age:-24h" }))} hint="last 24 hours" icon={<Sparkles />} iconTone="warn" />
              <Stat label="Events" value={stat(d?.events24h, e.href("/events"))} hint="last 24 hours" icon={<Activity />} />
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
                <Link to={e.href("/issues")} className={linkButton.ghostSm}>
                  All issues
                </Link>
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
          </>
        )
      )}
    </div>
  );
}
