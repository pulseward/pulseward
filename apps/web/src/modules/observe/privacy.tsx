// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { EyeOff } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { TagInput } from "@a31labs/rax/tag-input";
import { useToast } from "@a31labs/rax/toast";
import { api, projectPath } from "@/kernel/api";
import { useAction } from "@/kernel/data";
import { LoadError, useApi, useObserve } from "./lib";
import type { Redaction } from "./types";

const MASKS: { value: Redaction["mask"][number]; label: string }[] = [
  { value: "email", label: "Email addresses → [email]" },
  { value: "card", label: "Payment card numbers (Luhn-checked) → [card]" },
  { value: "iban", label: "IBANs (checksum-verified) → [iban]" },
  { value: "token", label: "Credentials: Bearer/Basic, JWTs, token=, password=, api_key= values → [token]" },
  { value: "ip", label: "IPv4 and IPv6 addresses → [ip]" },
];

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
      {!res.data ? <Skeleton width="100%" className="h-64" /> : <Form key={project.slug} path={path} initial={res.data} onSaved={res.reload} />}
    </div>
  );
}

function Form({ path, initial, onSaved }: { path: string; initial: Redaction; onSaved: () => void }) {
  const toast = useToast();
  const [dropKeys, setDropKeys] = useState(initial.dropKeys);
  const [mask, setMask] = useState<string[]>(initial.mask);
  const act = useAction();
  const save = () =>
    act.run(async () => {
      await api(path, { method: "PUT", body: { dropKeys, mask } });
      toast.show({ title: "Privacy settings saved", description: "They apply to data received from now on, within 30 seconds. Stored data is not changed.", tone: "ok", duration: 6000 });
      onSaved();
    });
  return (
    <>
      <Alert tone={initial.storeIp ? "info" : "ok"} title={initial.storeIp ? "Client IP addresses are stored" : "Client IP addresses are dropped"}>
        {initial.storeIp
          ? "An instance admin can drop them for every project with PULSEWARD_OBSERVE_STORE_IP=false. "
          : "This instance runs with PULSEWARD_OBSERVE_STORE_IP=false. "}
        Attributes: <span className="font-mono text-sm">{initial.ipKeys.join(", ")}</span>.
      </Alert>
      <Panel
        title="Redaction at ingest"
        description="Applies to logs, spans and metrics of this project from every ingest format."
        footer={
          <Button variant="primary" loading={act.busy} onClick={() => void save()}>
            Save
          </Button>
        }
      >
        <div className="flex flex-col gap-5">
          {act.message && <Alert tone="danger">{act.message}</Alert>}
          <Field
            label="Attribute keys to drop"
            hint="Removed from record, resource and metric attributes and from structured log bodies, at any depth. Up to 50; * matches any characters, e.g. http.request.header.*"
            error={act.field("dropKeys")}
          >
            <TagInput value={dropKeys} onValueChange={setDropKeys} max={50} mono placeholder="user.email, http.request.header.*" />
          </Field>
          <FieldGroup label="Mask in log bodies, span status messages and attribute values" error={act.field("mask")}>
            <div className="flex flex-col gap-2">
              {MASKS.map((m) => (
                <Checkbox
                  key={m.value}
                  label={m.label}
                  checked={mask.includes(m.value)}
                  onCheckedChange={(v) => setMask((x) => (v === true ? [...x, m.value] : x.filter((k) => k !== m.value)))}
                />
              ))}
            </div>
          </FieldGroup>
        </div>
      </Panel>
    </>
  );
}
