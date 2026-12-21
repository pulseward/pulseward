// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Checkbox } from "@a31labs/rax/checkbox";
import { Field, FieldGroup } from "@a31labs/rax/field";
import { Panel } from "@a31labs/rax/panel";
import { TagInput } from "@a31labs/rax/tag-input";
import { useToast } from "@a31labs/rax/toast";
import { api } from "@/kernel/api";
import { useAction } from "@/kernel/data";

/** A project's privacy rules at ingest (GET/PUT .../redaction of a product; server: internal/redact). */
export type RedactionRules = {
  /** Keys to drop: exact, or globs with `*`. */
  dropKeys: string[];
  /** Built-in masks for text. */
  mask: ("email" | "card" | "iban" | "token" | "ip")[];
};

const MASKS: { value: RedactionRules["mask"][number]; label: string }[] = [
  { value: "email", label: "Email addresses → [email]" },
  { value: "card", label: "Payment card numbers (Luhn-checked) → [card]" },
  { value: "iban", label: "IBANs (checksum-verified) → [iban]" },
  { value: "token", label: "Credentials: Bearer/Basic, JWTs, token=, password=, api_key= values → [token]" },
  { value: "ip", label: "IPv4 and IPv6 addresses → [ip]" },
];

/** Keys to drop and built-in masks, applied to a project's data before anything is stored. */
export function RedactionForm({
  path,
  initial,
  description,
  keys,
  maskLabel,
  onSaved,
}: {
  path: string;
  initial: RedactionRules;
  description: string;
  keys: { label: string; hint: string; placeholder: string };
  maskLabel: string;
  onSaved: () => void;
}) {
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
    <Panel
      title="Redaction at ingest"
      description={description}
      footer={
        <Button variant="primary" loading={act.busy} onClick={() => void save()}>
          Save
        </Button>
      }
    >
      <div className="flex flex-col gap-5">
        {act.message && <Alert tone="danger">{act.message}</Alert>}
        <Field
          label={keys.label}
          hint={keys.hint}
          error={act.field("dropKeys")}
        >
          <TagInput value={dropKeys} onValueChange={setDropKeys} max={50} mono placeholder={keys.placeholder} />
        </Field>
        <FieldGroup label={maskLabel} error={act.field("mask")}>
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
  );
}
