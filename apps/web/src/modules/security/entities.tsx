import { Link, useNavigate } from "react-router";
import { ButtonLink } from "@/kernel/button-link";
import { Badge } from "@a31labs/rax/badge";
import { Skeleton } from "@a31labs/rax/skeleton";
import { api, orgPath } from "@/kernel/api";
import { entityMarkdown } from "./ai";
import { fmtTime, LoadError, useApi, useSecurity, type Sec } from "./lib";
import { Related, Stats, Summary, userLinkItems } from "./profiles";
import type { AccountProfile, Action, IpProfile } from "./types";

// Sections of the core entity pages (ModuleDef.entities): the Security profile of an IP or account.

/** Blocked, allowed or neither, from the active actions. */
function BlockStatus({ actions }: { actions: Action[] }) {
  const active = actions.filter((a) => a.active && (a.type === "block" || a.type === "allow"));
  const block = active.find((a) => a.type === "block");
  const allow = active.find((a) => a.type === "allow");
  if (block) return <Badge tone="danger">{`Blocked${block.kind === "cidr" ? ` (range ${block.value})` : ""} ${block.expiresAt ? `until ${fmtTime(block.expiresAt)}` : "until revoked"}`}</Badge>;
  if (allow) return <Badge tone="ok">Allowed (exempt from rules)</Badge>;
  return <Badge tone="idle">Not blocked</Badge>;
}

function Profile({ s, p, filter, profileHref, reload }: { s: Sec; p: IpProfile | AccountProfile; filter: Record<string, string>; profileHref: string; reload: () => void }) {
  const navigate = useNavigate();
  return (
    <>
      <div className="flex flex-wrap items-center gap-3">
        <BlockStatus actions={p.actions} />
        <ButtonLink to={profileHref} size="sm">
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

type Ctx = { org: string; project: string | null; environment: string | null; value: string };
const query = (ctx: Ctx) => {
  const q = new URLSearchParams();
  if (ctx.project) q.set("project", ctx.project);
  if (ctx.environment) q.set("env", ctx.environment);
  return q.size ? `?${q}` : "";
};

export const ipMarkdown = async (ctx: Ctx) =>
  entityMarkdown("IP", ctx.value, await api<IpProfile>(`${orgPath(ctx.org)}/security/ips/${encodeURIComponent(ctx.value)}${query(ctx)}`));
export const userMarkdown = async (ctx: Ctx) => {
  const p = await api<AccountProfile>(`${orgPath(ctx.org)}/security/accounts/${encodeURIComponent(ctx.value)}${query(ctx)}`);
  // Never put the email into the text: the profile's key is its hash.
  return entityMarkdown("account", p.account, p);
};
