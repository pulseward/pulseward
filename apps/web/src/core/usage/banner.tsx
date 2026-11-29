// SPDX-License-Identifier: AGPL-3.0-only

import { Alert } from "@a31labs/rax/alert";
import { Link } from "react-router";
import { orgPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";
import { useApi } from "@/kernel/data";
import { textLink } from "@/kernel/entity-link";
import { PRODUCTS, fmtAmount, share, type OrgUsage } from "./lib";

/** Org overview: a warning while a product used 80 % or more of its monthly limit (usage viewers only). */
export function UsageBanner() {
  const { org, can } = useTenant();
  const data = useApi<OrgUsage>(can("usage.org.view") ? `${orgPath(org.slug)}/usage?months=1` : null).data;
  if (!data) return null;
  const near = PRODUCTS.flatMap((p) => {
    const l = data.limits[p.id];
    const s = share(data.used[p.id], l);
    return s !== null && s >= 0.8 ? [{ s, text: `${p.label} ${fmtAmount(p.id, data.used[p.id])} of ${fmtAmount(p.id, l.quota!)}` }] : [];
  });
  if (near.length === 0) return null;
  const full = near.some((n) => n.s >= 1);
  return (
    <Alert tone={full ? "danger" : "warn"} title={full ? "A usage limit is reached" : "Close to a usage limit"}>
      {near.map((n) => n.text).join(", ")}. At a limit, Errors, Observe and Security refuse new data until the next month (UTC) and Uptime refuses new monitors (existing ones keep running), unless the
      administrator of this Pulseward instance raises it.{" "}
      <Link to={`/${org.slug}/settings/usage`} className={textLink}>
        View usage
      </Link>
    </Alert>
  );
}
