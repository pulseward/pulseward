// SPDX-License-Identifier: AGPL-3.0-only

import { GitCommitHorizontal } from "lucide-react";
import { Panel } from "@a31labs/rax/panel";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { Copyable } from "@/kernel/copy";
import { ReleaseLink, useErrors } from "./lib";
import type { SuspectCommits } from "./types";

/**
 * The commits of the shown event's release that changed files of its in-app frames (sentry-cli
 * set-commits sends the changed files), else the release's first commits.
 */
export function SuspectCommitsPanel({ suspects, project }: { suspects: SuspectCommits; project: string }) {
  const e = useErrors();
  const s = suspects;
  return (
    <Panel
      icon={<GitCommitHorizontal />}
      title={s.suspect ? "Suspect commits" : "Commits in this release"}
      description={
        s.suspect
          ? "Commits of the event's release that changed files of its stack."
          : `No commit of the release changed files of this stack${s.total > s.commits.length ? `; the first ${s.commits.length} of ${s.total}` : ""}.`
      }
    >
      <div className="flex flex-col gap-3">
        <div className="text-sm">
          Release <ReleaseLink e={e} version={s.release} project={project} />
        </div>
        <ol className="m-0 flex list-none flex-col gap-3 p-0">
          {s.commits.map((c) => (
            <li key={c.id} className="flex min-w-0 flex-col gap-0.5">
              <span className="line-clamp-2 break-words" title={c.message}>
                {c.message.split("\n")[0] || "(no message)"}
              </span>
              <span className="flex flex-wrap items-center gap-x-2 text-sm text-ink-2">
                <Copyable value={c.id} what="commit ID" mono display={<span className="font-mono">{c.id.slice(0, 12)}</span>} />
                {c.author && <span>{c.author}</span>}
                {c.timestamp && <RelativeTime date={c.timestamp} />}
                {c.repository && <span className="truncate">{c.repository}</span>}
              </span>
              {c.files.length > 0 && (
                <span className="font-mono text-sm break-all text-ink-2">{c.files.join(", ")}</span>
              )}
            </li>
          ))}
        </ol>
      </div>
    </Panel>
  );
}
