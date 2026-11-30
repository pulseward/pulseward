// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { useSearchParams } from "react-router";
import { Filter } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Field } from "@a31labs/rax/field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Switch } from "@a31labs/rax/switch";
import { TagInput } from "@a31labs/rax/tag-input";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { ListSkeleton, useAction } from "@/kernel/data";
import { fmt, LoadError, useApi, useProjectErrors } from "./lib";
import type { CronSettings, FilterName, FilterStats, InboundFilters } from "./types";

const SWITCHES: { key: keyof InboundFilters; name: FilterName; label: string; hint: string }[] = [
  { key: "browserExtensions", name: "browser_extensions", label: "Browser extensions", hint: "Errors raised in extension code (chrome-extension://, moz-extension://, ...) and well-known extension error messages." },
  { key: "webCrawlers", name: "web_crawlers", label: "Web crawlers", hint: "Events from search engine bots, link previews and uptime checkers, by user agent." },
  { key: "legacyBrowsers", name: "legacy_browsers", label: "Legacy browsers", hint: "Internet Explorer, Edge before 79, Safari before 12, Firefox before 60, Chrome before 64 and similarly old browsers." },
  { key: "localhost", name: "localhost", label: "Localhost", hint: "Events from 127.0.0.1 or ::1, or with a request URL on localhost." },
];

/** A project's inbound filters: matching events are answered like stored ones but dropped. */
export function FiltersPage() {
  const e = useProjectErrors();
  const res = useApi<FilterStats>(`${e.projectApi}/filters`);
  const [edit, setEdit] = useState<InboundFilters | null>(null);
  const act = useAction();
  const toast = useToast();
  // ?message= (the issue page's "Filter like this"): an error message pattern added, not yet saved.
  const [params, setParams] = useSearchParams();
  const proposed = params.get("message")?.slice(0, 200) ?? "";
  if (res.error) return <LoadError title="Could not load the inbound filters" error={res.error} retry={res.reload} />;
  const saved = res.data?.filters;
  const propose = !!proposed && !!saved && !saved.errorMessages.includes(proposed);
  const v = edit ?? (saved && propose ? { ...saved, errorMessages: [...saved.errorMessages, proposed] } : saved);
  const counts: Partial<Record<FilterName, number>> = {};
  for (const s of res.data?.stats ?? []) counts[s.filter] = (counts[s.filter] ?? 0) + s.count;
  const dropped = (name: FilterName) => `${fmt(counts[name] ?? 0)} dropped in the last 30 days.`;

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (!v) return;
    void act.run(async () => {
      await api(`${e.projectApi}/filters`, { method: "PUT", body: v });
      setEdit(null);
      if (proposed)
        setParams(
          (p) => {
            p.delete("message");
            return p;
          },
          { replace: true },
        );
      res.reload();
      toast.show({ title: "Inbound filters saved", tone: "ok", duration: 4000 });
    });
  };

  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Filter />} title="Inbound filters" description="Drop noise before it is stored. Filtered events count towards the rate limit but not towards issues." />
      <form onSubmit={submit}>
        <Panel
          title={`Filters of ${e.project.name}`}
          description="Applies to events received after saving (other server instances within 30 seconds). New projects start with browser extensions and web crawlers filtered."
          footer={
            <Button variant="primary" type="submit" loading={act.busy} disabled={!v}>
              Save
            </Button>
          }
        >
          {!v && <ListSkeleton rows={6} />}
          {v && (
            <div className="flex flex-col gap-5">
              {act.message && <Alert tone="danger">{act.message}</Alert>}
              {propose && !edit && <Alert tone="info">The issue's title was added as an error message pattern for messages starting with it. Adjust it (* matches any text) and save to drop new events like it.</Alert>}
              {SWITCHES.map((s) => (
                <Field key={s.key} label={s.label} hint={`${s.hint} ${dropped(s.name)}`}>
                  <Checkbox label={`Filter ${s.label.toLowerCase()}`} checked={v[s.key] === true} onCheckedChange={(c) => setEdit({ ...v, [s.key]: c === true })} />
                </Field>
              ))}
              <Field
                label="Error messages"
                error={act.field("errorMessages")}
                hint={`Patterns matched against the message and "Type: value" of each exception, case-insensitive; * matches any text (e.g. *ResizeObserver loop*). At most 50. ${dropped("error_messages")}`}
              >
                <TagInput mono value={v.errorMessages} placeholder="Add a pattern and press Enter" onValueChange={(p) => setEdit({ ...v, errorMessages: p })} />
              </Field>
              <Field label="Releases" error={act.field("releases")} hint={`Patterns matched against the event's release, e.g. *-preview. At most 50. ${dropped("releases")}`}>
                <TagInput mono value={v.releases} placeholder="Add a pattern and press Enter" onValueChange={(p) => setEdit({ ...v, releases: p })} />
              </Field>
            </div>
          )}
        </Panel>
      </form>
      <CronsPanel projectApi={e.projectApi} />
    </div>
  );
}

/** Whether Sentry Crons check-ins may create Uptime heartbeat monitors; saved on toggle. */
function CronsPanel({ projectApi }: { projectApi: string }) {
  const res = useApi<CronSettings>(`${projectApi}/crons`);
  const act = useAction();
  const toast = useToast();
  const set = (on: boolean) =>
    void act.run(async () => {
      await api(`${projectApi}/crons`, { method: "PUT", body: { createMonitors: on } });
      res.reload();
      toast.show({ title: on ? "Check-ins now create monitors" : "Check-ins only ping existing monitors", tone: "ok", duration: 4000 });
    });
  return (
    <Panel
      title="Sentry Crons check-ins"
      description="Check-ins ping the Uptime heartbeat monitor with the same name. The DSN is public, so anyone holding it could create monitors that then alert: off, check-ins only ping monitors that already exist with the same name."
    >
      {res.error && <LoadError title="Could not load the check-in setting" error={res.error} retry={res.reload} />}
      {act.message && <Alert tone="danger">{act.message}</Alert>}
      {!res.data && !res.error && <ListSkeleton rows={1} />}
      {res.data && (
        <Switch label="Create Uptime monitors from Sentry Crons check-ins" checked={res.data.createMonitors} disabled={act.busy} onCheckedChange={set} />
      )}
    </Panel>
  );
}
