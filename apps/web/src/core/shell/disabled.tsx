// SPDX-License-Identifier: AGPL-3.0-only

import { ButtonLink } from "@a31labs/rax/button";
import { EmptyState } from "@a31labs/rax/empty-state";
import { useTenant } from "@/kernel/context";
import type { ModuleDef } from "@/kernel/module";

/** A disabled product's URL opened directly (TenantContext.moduleEnabled is false): says so, with the setting for admins. */
export function ProductDisabled({ module }: { module: ModuleDef }) {
  const { org, project, can } = useTenant();
  const byOrg = !!org.disabledModules?.includes(module.id);
  const where = byOrg ? "this organization" : project ? `project ${project.name}` : "every project of this organization";
  let settings: string | null = null;
  if (byOrg) settings = can("tenancy.org.manage") ? `/${org.slug}/settings` : null;
  else if (can("tenancy.projects.manage")) settings = project ? `/${org.slug}/${project.slug}/settings` : `/${org.slug}/settings/projects`;
  return (
    <EmptyState
      title="This product is disabled"
      description={`${module.label} is turned off for ${where}. Data is still collected; it is only hidden here.`}
      action={
        settings ? (
          <ButtonLink href={settings} variant="primary">
            Open settings
          </ButtonLink>
        ) : (
          <ButtonLink href={`/${org.slug}`}>Back to {org.name}</ButtonLink>
        )
      }
    />
  );
}
