// SPDX-License-Identifier: AGPL-3.0-only

import { useNavigate } from "react-router";
import { ButtonLink } from "@a31labs/rax/button";
import { Skeleton } from "@a31labs/rax/skeleton";
import { api, orgPath } from "@/kernel/api";
import type { EntityContext } from "@/kernel/module";
import { entityMarkdown } from "./ai";
import { LoadError, useApi, useSecurity, type Sec } from "./lib";
import { AccountActions, BlockStatus, IpActions, Related, Stats, Summary, userLinkItems } from "./profiles";
import type { AccountProfile, IpProfile } from "./types";

// Sections of the core entity pages (ModuleDef.entities): the Security profile of an IP or account.

function Profile({ s, p, filter, profileHref, reload }: { s: Sec; p: IpProfile | AccountProfile; filter: Record<string, string>; profileHref: string; reload: () => void }) {
  const navigate = useNavigate();
  return (
    <>
      <div className="flex flex-wrap items-center gap-3">
        <BlockStatus p={p} />
        {"ipHash" in p ? <IpActions s={s} p={p} reload={reload} size="sm" /> : <AccountActions s={s} p={p} reload={reload} size="sm" />}
        <ButtonLink href={profileHref} size="sm">
          Full security profile
        </ButtonLink>
      </div>
      <Stats s={s} st={p.stats} filter={filter} />
      <Summary s={s} st={p.stats} filter={filter} extra={"userLinks" in p ? userLinkItems(p) : []} />
      <Related s={s} p={p} navigate={navigate} reload={reload} />
    </>
  );
}

export function IpSection({ value }: { value: string }) {
  const s = useSecurity();
  const res = useApi<IpProfile>(s.api(`/ips/${encodeURIComponent(value)}`));
  if (res.error) return <LoadError title="Could not load the security profile" error={res.error} retry={res.reload} />;
  if (!res.data) return <Skeleton width="100%" className="h-32" />;
  return <Profile s={s} p={res.data} filter={{ ip: value }} profileHref={s.href(`/ips/${encodeURIComponent(value)}`)} reload={res.reload} />;
}

export function UserSection({ value }: { value: string }) {
  const s = useSecurity();
  const res = useApi<AccountProfile>(s.api(`/accounts/${encodeURIComponent(value)}`));
  if (res.error) return <LoadError title="Could not load the security profile" error={res.error} retry={res.reload} />;
  if (!res.data) return <Skeleton width="100%" className="h-32" />;
  // The server keys an email by its hash, like the SDK does: the profile page takes that key.
  const key = res.data.account;
  return <Profile s={s} p={res.data} filter={{ account: key }} profileHref={s.href(`/accounts/${encodeURIComponent(key)}`)} reload={res.reload} />;
}

const query = (ctx: EntityContext) => {
  const q = new URLSearchParams();
  if (ctx.project) q.set("project", ctx.project);
  if (ctx.environment) q.set("env", ctx.environment);
  return q.size ? `?${q}` : "";
};

export const ipMarkdown = async (ctx: EntityContext) =>
  entityMarkdown("IP", ctx.value, await api<IpProfile>(`${orgPath(ctx.org)}/security/ips/${encodeURIComponent(ctx.value)}${query(ctx)}`));
export const userMarkdown = async (ctx: EntityContext) => {
  const p = await api<AccountProfile>(`${orgPath(ctx.org)}/security/accounts/${encodeURIComponent(ctx.value)}${query(ctx)}`);
  // Never put the email into the text: the profile's key is its hash.
  return entityMarkdown("account", p.account, p);
};
