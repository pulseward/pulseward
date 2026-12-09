// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Button, ButtonLink } from "@a31labs/rax/button";
import { FileCode, Terminal, Trash2 } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { CodeBlock } from "@a31labs/rax/code-block";
import { ConfirmDialog } from "@a31labs/rax/confirm-dialog";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { IconButton } from "@a31labs/rax/icon-button";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Progress } from "@a31labs/rax/progress";
import { SelectionBar } from "@a31labs/rax/selection-bar";
import { RelativeTime } from "@a31labs/rax/relative-time";
import { TabPanel, Tabs } from "@a31labs/rax/tabs";
import { api } from "@/kernel/api";
import { Copyable } from "@/kernel/copy";
import { fmt, ReleaseLink, useApi, useProjectErrors } from "./lib";
import type { ArtifactBundle, SourceMaps } from "./types";

const bytes = (n: number) =>
  n < 1024
    ? `${n} B`
    : n < 1024 ** 2
      ? `${(n / 1024).toFixed(1)} KiB`
      : n < 1024 ** 3
        ? `${(n / 1024 ** 2).toFixed(1)} MiB`
        : `${(n / 1024 ** 3).toFixed(1)} GiB`;

const SETUPS = [
  {
    value: "vite",
    label: "Vite",
    title: "vite.config.ts",
    code: () => `npm install --save-dev @sentry/vite-plugin

import { defineConfig } from "vite";
import { sentryVitePlugin } from "@sentry/vite-plugin";

export default defineConfig({
  build: { sourcemap: "hidden" },
  plugins: [
    sentryVitePlugin({
      url: process.env.SENTRY_URL,
      authToken: process.env.SENTRY_AUTH_TOKEN,
      org: process.env.SENTRY_ORG,
      project: process.env.SENTRY_PROJECT,
      release: { name: process.env.RELEASE },
      sourcemaps: { filesToDeleteAfterUpload: ["./dist/**/*.map"] },
      telemetry: false,
    }),
  ],
});`,
  },
  {
    value: "webpack",
    label: "webpack",
    title: "webpack.config.js",
    code: () => `npm install --save-dev @sentry/webpack-plugin

const { sentryWebpackPlugin } = require("@sentry/webpack-plugin");

module.exports = {
  devtool: "hidden-source-map",
  plugins: [
    sentryWebpackPlugin({
      url: process.env.SENTRY_URL,
      authToken: process.env.SENTRY_AUTH_TOKEN,
      org: process.env.SENTRY_ORG,
      project: process.env.SENTRY_PROJECT,
      telemetry: false,
    }),
  ],
};`,
  },
  {
    value: "cli",
    label: "sentry-cli",
    title: "Shell",
    code: (origin: string) => `export SENTRY_URL=${origin}

npx @sentry/cli sourcemaps inject ./dist
npx @sentry/cli sourcemaps upload --release "$RELEASE" ./dist`,
  },
];

/** Uploaded source map bundles and how to upload them. */
export function SourceMapsPage() {
  const e = useProjectErrors();
  const res = useApi<SourceMaps>(`${e.projectApi}/sourcemaps`);
  const [tab, setTab] = useState(SETUPS[0]!.value);
  const [deleting, setDeleting] = useState<string[] | null>(null); // bundle IDs
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const origin = window.location.origin;
  const env = `SENTRY_URL=${origin}
SENTRY_AUTH_TOKEN=<an Errors upload key of this project>
SENTRY_ORG=${e.org.slug}
SENTRY_PROJECT=${e.project.slug}`;

  const files = (res.data?.bundles ?? []).filter((b) => deleting?.includes(b.id)).reduce((n, b) => n + b.files, 0);
  const columns: Column<ArtifactBundle>[] = [
    { id: "createdAt", header: "Uploaded", cell: (b) => <RelativeTime date={b.createdAt} />, sortValue: (b) => b.createdAt, firstSort: "desc" },
    { id: "release", header: "Release", cell: (b) => (b.release ? <ReleaseLink e={e} version={b.release} /> : null), sortValue: (b) => b.release || null, hideable: true },
    { id: "bundleId", header: "Bundle ID", cell: (b) => <Copyable value={b.bundleId} what="bundle ID" mono display={<span className="block max-w-28 truncate">{b.bundleId}</span>} />, sortValue: (b) => b.bundleId, defaultHidden: true, hideable: true },
    { id: "dist", header: "Dist", cell: (b) => (b.dist ? <span className="font-mono">{b.dist}</span> : null), sortValue: (b) => b.dist || null, hideable: true },
    { id: "files", header: "Files", numeric: true, cell: (b) => fmt(b.files), sortValue: (b) => b.files, firstSort: "desc", hideable: true },
    { id: "debugIds", header: "Debug IDs", numeric: true, cell: (b) => fmt(b.debugIds), sortValue: (b) => b.debugIds, firstSort: "desc", hideable: true },
    { id: "size", header: "Size", numeric: true, cell: (b) => bytes(b.size), sortValue: (b) => b.size, firstSort: "desc", hideable: true },
    { id: "lastUsedAt", header: "Last used", cell: (b) => <RelativeTime date={b.lastUsedAt} />, sortValue: (b) => b.lastUsedAt, firstSort: "desc", hideable: true },
    {
      id: "actions",
      header: "Actions",
      actions: true,
      cell: (b) => <IconButton variant="ghost" size="sm" icon={<Trash2 aria-hidden />} label={`Delete bundle uploaded ${new Date(b.createdAt).toLocaleString()}`} onClick={() => setDeleting([b.id])} />,
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<FileCode />} title="Source maps" />
      <DataTable
        title="Uploaded bundles"
        description="Stack traces of minified JavaScript are mapped back to your source code when the event arrives. Bundles unused for the retention period are deleted."
        toolbar={
          res.data && (
            <Progress className="w-full sm:w-72" label="Storage" value={res.data.used} max={res.data.quota} valueLabel={`${bytes(res.data.used)} of ${bytes(res.data.quota)}`} />
          )
        }
        label="Uploaded bundles"
        rows={res.data?.bundles ?? []}
        columns={columns}
        getRowId={(b) => b.id}
        selectable
        selected={selected}
        onSelectedChange={setSelected}
        state={res.state}
        error={res.error?.message}
        onRetry={res.reload}
        empty={{ title: "No source maps yet", description: "Upload them from your build with the Sentry bundler plugin or sentry-cli, see below." }}
      />
      {selected.size > 0 && (
        <SelectionBar count={selected.size} onClear={() => setSelected(new Set())} label={selected.size === 1 ? "bundle selected" : "bundles selected"} sticky>
          <Button size="sm" variant="danger" onClick={() => setDeleting([...selected])}>
            Delete
          </Button>
        </SelectionBar>
      )}
      <Panel icon={<Terminal />} title="Upload from your build" description="Use the official Sentry tooling. Set these variables in your build or CI:">
        <div className="flex flex-col gap-5">
          <CodeBlock title=".env" code={env} />
          <p className="m-0">
            Create an <strong>Upload key</strong> for source maps in the project&apos;s API keys and keep it secret (CI only). The DSN key cannot upload:
            it ships in your browser bundle. Builds inject debug IDs that tie each file to its source map; without them, files are matched by release
            and URL.
          </p>
          {e.can("tenancy.keys.manage") && (
            <div>
              <ButtonLink href={e.projectHref("/settings/keys")}>
                Create an Upload key
              </ButtonLink>
            </div>
          )}
          <Tabs value={tab} onValueChange={setTab} items={SETUPS.map(({ value, label }) => ({ value, label }))}>
            {SETUPS.map((s) => (
              <TabPanel key={s.value} value={s.value} className="pt-4">
                <CodeBlock title={s.title} code={s.code(origin)} />
              </TabPanel>
            ))}
          </Tabs>
        </div>
      </Panel>
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => !open && setDeleting(null)}
        title={deleting?.length === 1 ? "Delete this bundle?" : `Delete ${fmt(deleting?.length ?? 0)} bundles?`}
        description={`Their ${fmt(files)} files are deleted for good. Events received afterwards from builds that used them stay minified until you upload them again.`}
        confirmLabel={deleting?.length === 1 ? "Delete bundle" : "Delete bundles"}
        onConfirm={async () => {
          // ponytail: one DELETE per bundle (at most 100 listed, each audited); a bulk route if that ever gets slow
          await Promise.all(deleting!.map((id) => api(`${e.projectApi}/sourcemaps/${id}`, { method: "DELETE" }))).finally(res.reload);
          setDeleting(null);
          setSelected(new Set());
        }}
      />
      {res.data && res.data.used > res.data.quota * 0.9 && <Alert tone="warn">Storage is almost full. Delete old bundles to make room for new uploads, or ask the administrator of this Pulseward instance to raise the limit.</Alert>}
    </div>
  );
}
