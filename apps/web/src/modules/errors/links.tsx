// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { ExternalLink, Link2, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { api } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { useAction } from "@/kernel/data";
import { textLink, useErrors } from "./lib";
import type { Issue } from "./types";

/** A link's text: its title, else the URL without the scheme. */
export const linkLabel = (l: { url: string; title: string }) => l.title || l.url.replace(/^https?:\/\//, "");

/** The issue's external links (tickets in Jira, Linear, GitHub, ...): open, copy, add and remove. */
export function LinksPanel({ issue, issueId, onChanged }: { issue: Issue; issueId: string; onChanged: () => void }) {
  const e = useErrors();
  const links = issue.links ?? [];
  const canManage = e.canIn(issue.project, "errors.issues.manage");
  const [url, setUrl] = useState("");
  const [title, setTitle] = useState("");
  const add = useAction();
  const del = useAction();
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    void add.run(async () => {
      await api(e.issueApi(issueId, "/links"), { method: "POST", body: { url: url.trim(), title: title.trim() } });
      setUrl("");
      setTitle("");
      onChanged();
    });
  };
  if (!links.length && !canManage) return null;
  return (
    <Panel icon={<Link2 />} title="External links" description={canManage ? "Tickets and documents about this issue." : undefined}>
      <div className="flex flex-col gap-4">
        {links.length === 0 ? (
          <p className="m-0 text-ink-2">No links yet.</p>
        ) : (
          <ul className="m-0 flex list-none flex-col gap-2 p-0" aria-label="External links">
            {links.map((l) => (
              <li key={l.id} className="flex min-w-0 items-center gap-2">
                <Copyable
                  value={l.url}
                  what="link"
                  display={
                    <a href={l.url} target="_blank" rel="noopener noreferrer" className={`inline-flex min-w-0 items-center gap-1 break-all ${textLink}`} title={l.url}>
                      {linkLabel(l)} <ExternalLink aria-hidden className="size-3.5 shrink-0" />
                    </a>
                  }
                />
                {canManage && (
                  <IconButton
                    size="sm"
                    variant="ghost"
                    className="ml-auto"
                    label={`Remove link ${linkLabel(l)}`}
                    icon={<Trash2 aria-hidden />}
                    disabled={del.busy}
                    onClick={() =>
                      void del.run(async () => {
                        await api(e.issueApi(issueId, `/links/${l.id}`), { method: "DELETE" });
                        onChanged();
                      })
                    }
                  />
                )}
              </li>
            ))}
          </ul>
        )}
        {del.error && <Alert tone="danger">{del.error.message}</Alert>}
        {canManage && (
          <form onSubmit={submit} className="flex flex-col gap-2">
            <Field label="Link" error={add.field("url") ?? add.message}>
              <Input type="url" value={url} onChange={(ev) => setUrl(ev.target.value)} placeholder="https://linear.app/acme/issue/ENG-42" maxLength={2000} />
            </Field>
            <Field label="Title" hint="Optional" error={add.field("title")}>
              <Input value={title} onChange={(ev) => setTitle(ev.target.value)} placeholder="ENG-42" maxLength={200} />
            </Field>
            <Button type="submit" size="sm" className="self-start" loading={add.busy} disabled={!url.trim()}>
              Add link
            </Button>
          </form>
        )}
      </div>
    </Panel>
  );
}
