import { Link, useNavigate } from "react-router";
import { ButtonLink } from "@/kernel/button-link";
import { Activity, Bug, CircleAlert, Flame, Sparkles } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { DataTable } from "@a31labs/rax/data-table";
import { SetupGuide, StepLink } from "@/kernel/setup-guide";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { StatGrid } from "@a31labs/rax/stat";
import { StatLink } from "@/kernel/stat-link";
import { CopyForAI } from "@/kernel/copy-for-ai";
import { overviewMarkdown } from "./ai";
import { EventsChart, fmt, shortId, useApi, useErrors } from "./lib";
import { issueColumns } from "./issues";
import type { Overview } from "./types";

export function OverviewPage() {
  const e = useErrors();
  const navigate = useNavigate();
  const res = useApi<Overview>(e.api("/overview"));
  const d = res.data;
  const stat = (n: number | undefined, to: string) => (n === undefined ? { value: "–" } : { value: fmt(n), to });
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
        <SetupGuide
          title="No errors yet"
          description="Pulseward speaks the Sentry protocol: your app keeps the official Sentry SDK, only its DSN points here."
          prompt={async () => (await import("./connect")).integrationPrompt(window.location.origin)}
          steps={[
            {
              label: "Get a DSN",
              description: e.can("errors.settings.manage") ? (
                <>
                  Create a key and DSN for your project in <StepLink to={e.href("/settings")}>Errors settings</StepLink>.
                </>
              ) : (
                "Ask an admin of this project for a DSN."
              ),
            },
            {
              label: "Add the Sentry SDK",
              description: "Install the Sentry SDK for your platform (e.g. @sentry/nextjs, @sentry/node, sentry-sdk) and pass the DSN to Sentry.init. The settings page has snippets.",
            },
            {
              label: "Send a test error",
              description: 'Call Sentry.captureException(new Error("Pulseward test")) or throw an error in your app. It shows up here within seconds.',
            },
          ]}
        />
      ) : (
        !res.error && (
          <>
            <StatGrid separate>
              <StatLink label="Unresolved issues" {...stat(d?.unresolved, e.href("/issues"))} hint="need attention" icon={<CircleAlert />} iconTone="danger" />
              <StatLink label="New issues" {...stat(d?.newIssues24h, e.href("/issues", { status: "all", sort: "firstSeen", q: "age:-24h" }))} hint="last 24 hours" icon={<Sparkles />} iconTone="warn" />
              <StatLink label="Events" {...stat(d?.events24h, e.href("/events"))} hint="last 24 hours" icon={<Activity />} />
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
                <ButtonLink to={e.href("/issues")} variant="ghost" size="sm">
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
          </>
        )
      )}
    </div>
  );
}
