// SPDX-License-Identifier: AGPL-3.0-only

import { EyeOff } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { PageHeader } from "@a31labs/rax/page-header";
import { Skeleton } from "@a31labs/rax/skeleton";
import { projectPath } from "@/kernel/api";
import { RedactionForm } from "@/kernel/redaction-form";
import { LoadError, useApi, useObserve } from "./lib";
import type { Redaction } from "./types";

/** Per-project redaction at ingest: attribute keys to drop and built-in masks, applied before anything is stored. */
export function PrivacyPage() {
  const o = useObserve();
  const project = o.project!; // nav `project`: the shell asks for a project first
  const path = `${projectPath(o.org.slug, project.slug)}/observe/redaction`;
  const res = useApi<Redaction>(path);
  if (res.error) return <LoadError title="Could not load the privacy settings" error={res.error} retry={res.reload} />;
  return (
    <div className="flex max-w-3xl flex-col gap-4">
      <PageHeader icon={<EyeOff />} title={`Privacy of ${project.name}`} description="Redaction runs at ingest: removed values never reach the database." />
      {!res.data ? (
        <Skeleton width="100%" className="h-64" />
      ) : (
        <>
          <Alert tone={res.data.storeIp ? "info" : "ok"} title={res.data.storeIp ? "Client IP addresses are stored" : "Client IP addresses are dropped"}>
            {res.data.storeIp
              ? "An instance admin can drop them for every project with PULSEWARD_OBSERVE_STORE_IP=false. "
              : "This instance runs with PULSEWARD_OBSERVE_STORE_IP=false. "}
            Attributes: <span className="font-mono text-sm">{res.data.ipKeys.join(", ")}</span>.
          </Alert>
          <RedactionForm
            key={project.slug}
            path={path}
            initial={res.data}
            onSaved={res.reload}
            description="Applies to logs, spans and metrics of this project from every ingest format."
            keys={{
              label: "Attribute keys to drop",
              hint: "Removed from record, resource and metric attributes and from structured log bodies, at any depth. Up to 50; * matches any characters, e.g. http.request.header.*",
              placeholder: "user.email, http.request.header.*",
            }}
            maskLabel="Mask in log bodies, span status messages and attribute values"
          />
        </>
      )}
    </div>
  );
}
