// SPDX-License-Identifier: AGPL-3.0-only

import { Fragment, useState } from "react";
import { Link } from "react-router";
import { Badge } from "@a31labs/rax/badge";
import { ButtonLink } from "@a31labs/rax/button";
import { CodeBlock } from "@a31labs/rax/code-block";
import { CopyField } from "@a31labs/rax/copy-field";
import { DataTable, type Column } from "@a31labs/rax/data-table";
import { FilterBar } from "@a31labs/rax/filter-bar";
import { Panel } from "@a31labs/rax/panel";
import { Select } from "@a31labs/rax/select";
import { useApi } from "@/kernel/data";
import { Copyable } from "@/kernel/copy";
import { textLink } from "@/kernel/entity-link";

export type ApiRoute = { method: string; path: string; module: string; permission?: string; scope: "user" | "org" | "project" | "orgwide" };
type Reference = { routes: ApiRoute[]; reference: string; mcpUrl: string };

const methodTone = { GET: "info", POST: "ok", PUT: "warn", PATCH: "warn", DELETE: "danger" } as const;
const scopeLabel: Record<ApiRoute["scope"], string> = {
  user: "Signed-in user",
  org: "Organization",
  project: "Project in the path",
  orgwide: "All projects, ?project= filters",
};

/** A path that line-breaks only after a slash. */
function breakable(path: string) {
  return path.split("/").map((seg, i) => (
    <Fragment key={i}>
      {i > 0 && (
        <>
          /<wbr />
        </>
      )}
      {seg}
    </Fragment>
  ));
}

/** Whether a route matches the module filter ("" = all) and the search text (path, permission, method). */
export function routeMatches(r: ApiRoute, module: string, query: string): boolean {
  if (module && r.module !== module) return false;
  const q = query.trim().toLowerCase();
  return !q || `${r.method} ${r.path} ${r.permission ?? ""}`.toLowerCase().includes(q);
}

/** Account > API reference: how to call the API, every route (from the server), the request reference. */
export function ApiReferencePage() {
  const ref = useApi<Reference>("/api/v1/reference");
  const data = ref.data;
  const [query, setQuery] = useState("");
  const [module, setModule] = useState("");

  const origin = window.location.origin;
  const modules = [...new Set((data?.routes ?? []).map((r) => r.module))].sort();
  const rows = (data?.routes ?? []).filter((r) => routeMatches(r, module, query));
  const columns: Column<ApiRoute>[] = [
    { id: "method", header: "Method", cell: (r) => <Badge tone={methodTone[r.method as keyof typeof methodTone] ?? "neutral"}>{r.method}</Badge>, sortValue: (r) => r.method },
    { id: "path", header: "Path", hideable: true, wrap: true, cell: (r) => <Copyable value={r.path} what="path" mono display={<code className="font-mono [word-break:normal]">{breakable(r.path)}</code>} />, sortValue: (r) => r.path },
    { id: "module", header: "Module", hideable: true, cell: (r) => r.module, sortValue: (r) => r.module },
    { id: "permission", header: "Permission", hideable: true, wrap: true, cell: (r) => (r.permission ? <code className="font-mono">{r.permission}</code> : "None"), sortValue: (r) => r.permission ?? "" },
    { id: "scope", header: "Applies to", hideable: true, wrap: true, cell: (r) => scopeLabel[r.scope], sortValue: (r) => r.scope },
  ];

  return (
    <>
      <Panel
        title="Using the API"
        description="Everything the dashboard does goes through this JSON API. Send a personal API token; it acts as you, limited to its access."
      >
        <div className="flex flex-col gap-4">
          <p className="m-0 text-sm text-ink-2">
            Create a token under <Link to="/account/tokens" className="text-accent-text hover:underline">API tokens</Link>. A 422 answer lists the invalid fields, a 404 means missing or not permitted (the
            same answer on purpose), a 403 <code className="font-mono">token_not_allowed</code> means the route needs a dashboard session.
          </p>
          <div>
            <ButtonLink href="/account/api/explorer" variant="secondary">
              Open the API explorer
            </ButtonLink>
          </div>
          <p className="m-0 text-sm text-ink-2">
            The explorer lists the same routes with their parameters and sends requests as you (or with a token you enter). The OpenAPI description is at{" "}
            <Copyable
              value={`${origin}/api/v1/openapi.json`}
              what="OpenAPI URL"
              display={
                <a href="/api/v1/openapi.json" target="_blank" rel="noreferrer" className={`font-mono ${textLink}`}>
                  /api/v1/openapi.json
                </a>
              }
            />
          </p>
          <CopyField showLabel label="Base URL" value={`${origin}/api/v1`} />
          <CodeBlock
            title="Example: list your organizations"
            language="bash"
            code={`curl -H "Authorization: Bearer $PULSEWARD_TOKEN" ${origin}/api/v1/orgs`}
            wrap
          />
          <CodeBlock
            title="Errors"
            language="json"
            code={`{"error": {"code": "invalid", "message": "Some fields are invalid.", "fields": {"name": "is required"}}}`}
            wrap
          />
        </div>
      </Panel>
      <Panel
        title="AI assistants (MCP)"
        description="Connect an assistant once and it can call these routes for you, with tools to set up a project, its keys, monitors and alerts."
      >
        <div className="flex flex-col gap-3">
          <CopyField showLabel label="MCP endpoint (Streamable HTTP)" value={data?.mcpUrl ?? `${origin}/mcp`} />
          <p className="m-0 text-sm text-ink-2">
            The client setup is on <Link to="/account/tokens" className="text-accent-text hover:underline">API tokens</Link>.
          </p>
        </div>
      </Panel>
      <DataTable
        label="API routes"
        title="Routes"
        description="Every route an API token can call, with the permission it checks. Paths with {org} and {project} take slugs."
        rows={rows}
        columns={columns}
        getRowId={(r) => `${r.method} ${r.path}`}
        state={ref.state}
        error={ref.error?.message}
        onRetry={ref.reload}
        pageSize={50}
        toolbar={
          <FilterBar query={query} onQueryChange={setQuery} placeholder="Search path or permission" active={module ? 1 : 0}>
            <Select value={module} onValueChange={setModule} aria-label="Module" items={[{ value: "", label: "All modules" }, ...modules.map((m) => ({ value: m, label: m }))]} />
          </FilterBar>
        }
        empty={{ title: "No matching routes" }}
      />
      {data && <CodeBlock title="Request bodies of the setup routes" language="markdown" code={data.reference} wrap />}
    </>
  );
}
