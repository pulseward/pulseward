// SPDX-License-Identifier: AGPL-3.0-only

import { EyeOff } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { PageHeader } from "@a31labs/rax/page-header";
import { Skeleton } from "@a31labs/rax/skeleton";
import { RedactionForm } from "@/kernel/redaction-form";
import { LoadError, useApi, useProjectErrors } from "./lib";
import type { Redaction } from "./types";

/** Per-project privacy rules: fields to filter and built-in masks, applied to events before anything is stored. */
export function PrivacyPage() {
  const e = useProjectErrors();
  const path = `${e.projectApi}/redaction`;
  const res = useApi<Redaction>(path);
  if (res.error) return <LoadError title="Could not load the privacy settings" error={res.error} retry={res.reload} />;
  return (
    <div className="flex max-w-3xl flex-col gap-4">
      <PageHeader icon={<EyeOff />} title={`Privacy of ${e.project.name}`} description="Redaction runs at ingest: removed values never reach the database." />
      <Alert tone="info" title="Always filtered">
        Fields named like password, secret, token, auth, card or ssn, cookies and authorization headers, bearer tokens and JWTs.{" "}
        {res.data && !res.data.storeIp && "This instance runs with PULSEWARD_ERRORS_STORE_IP=false, so client IP addresses are not stored either."}
      </Alert>
      {!res.data ? (
        <Skeleton width="100%" className="h-64" />
      ) : (
        <RedactionForm
          key={e.project.slug}
          path={path}
          initial={res.data}
          onSaved={res.reload}
          description="Applies to error events of this project, on top of what is always filtered. Which issue an event belongs to does not change."
          keys={{
            label: "Fields to filter",
            hint: "Replaced with [Filtered] in tags, extra data, contexts, breadcrumb data, local variables, request headers, body and query parameters, at any depth; removed from the user. Up to 50, any case; * matches any characters, e.g. *phone*",
            placeholder: "phone, address*",
          }}
          maskLabel="Mask in messages, exception values, breadcrumbs, URLs and field values"
        />
      )}
      <p className="m-0 text-sm text-ink-2">A masked email, user name or ID is removed from the event's user. If the app sends no other user ID, such events no longer count towards affected users.</p>
    </div>
  );
}
