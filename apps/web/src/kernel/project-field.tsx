// SPDX-License-Identifier: AGPL-3.0-only

import { Field } from "@a31labs/rax/field";
import { Select } from "@a31labs/rax/select";
import { useTenant } from "./context";

/**
 * The project a new entity (monitor, rule, page) is created in, on org-wide pages: a select of the
 * projects where the user holds `permission`; with a project filter only its field error, if any.
 */
export function ProjectField({ value, onChange, permission, error }: { value: string; onChange: (slug: string) => void; permission: string; error?: string }) {
  const { project, projectsWith } = useTenant();
  if (project) return error ? <p className="m-0 text-sm text-danger-ink">Project: {error}</p> : null;
  const items = projectsWith(permission).map((p) => ({ value: p.slug, label: p.name }));
  return (
    <Field label="Project" hint="Where it belongs; who can see and manage it follows the project's permissions." error={error}>
      <Select value={value} onValueChange={onChange} items={items} placeholder="Choose a project" />
    </Field>
  );
}

/**
 * The default project for a new entity: `preferred` (e.g. `?project=` of a "Create alert" link) or
 * the project filter when the user holds `permission` there, else the only such project, else ""
 * (never a silent pick among several).
 */
export function useDefaultProject(permission: string, preferred?: string | null) {
  const { project, projectsWith } = useTenant();
  const list = projectsWith(permission);
  const pick = [preferred, project?.slug].find((p) => p && list.some((x) => x.slug === p));
  return pick ?? (list.length === 1 ? list[0]!.slug : "");
}
