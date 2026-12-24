// SPDX-License-Identifier: AGPL-3.0-only

import { Suspense, useEffect, useState, type ReactNode } from "react";
import { useParams } from "react-router";
import { Network, UserRound } from "lucide-react";
import { EmptyState } from "@a31labs/rax/empty-state";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Skeleton } from "@a31labs/rax/skeleton";
import { useTenant } from "@/kernel/context";
import { Copyable } from "@/kernel/copy";
import { AiActions } from "@/kernel/ai-actions";
import { CopyForAI, md } from "@/kernel/copy-for-ai";
import { countryFlag, GeoAttribution, geoLookup, type GeoLocation } from "@/kernel/geo";
import type { EntityKind, ModuleDef } from "@/kernel/module";
import { modules as allModules } from "@/modules";
import { visibleModules } from "./routing";

// URL values go into API paths: accept only their real shapes.
const validIp = (s: string) => /^[0-9a-f.:]{2,45}$/i.test(s) && (s.includes(".") || s.includes(":"));
const validUser = (s: string) => s.trim() !== "" && s.length <= 200;

/**
 * The page of an entity spanning modules: a header with copy and Copy for AI, the shell's own
 * summary, then each visible module's section (ModuleDef.entities) under the module's name.
 */
function EntityPage({ kind, value, icon, title, summary, aiSummary, modules }: {
  kind: EntityKind;
  value: string;
  icon: ReactNode;
  title: string;
  summary: ReactNode;
  aiSummary: () => string;
  modules: ModuleDef[];
}) {
  const { org, project, environment, can, moduleEnabled } = useTenant();
  const sections = visibleModules(modules, can, moduleEnabled).flatMap((m) => (m.entities?.[kind] ? [{ m, def: m.entities[kind] }] : []));
  const copy = async () => {
    const parts = await Promise.all(
      sections.map(({ def }) => def.markdown?.({ org: org.slug, project: project?.slug ?? null, environment, value }).catch(() => "") ?? ""),
    );
    return md.join(
      md.heading(1, `${title} in Pulseward (organization ${org.name}${project ? `, project ${project.slug}` : ", all projects"})`),
      aiSummary(),
      ...parts,
      `Please analyze what this ${kind === "ip" ? "IP address" : "user"} did across these products: is anything suspicious or broken, how are the findings related, and what should we do next?`,
    );
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        icon={icon}
        title={title}
        actions={
          <>
            <AiActions org={org.slug} prompt="analyze" />
            <CopyForAI getText={copy} />
          </>
        }
      />
      {summary}
      {sections.length === 0 ? (
        <Panel>
          <EmptyState title="Nothing to show" description="None of the products you can see records data about this." />
        </Panel>
      ) : (
        sections.map(({ m, def }) => (
          <section key={m.id} className="flex min-w-0 flex-col gap-3" aria-labelledby={`entity-${m.id}`}>
            <h2 id={`entity-${m.id}`} className="m-0 flex items-center gap-2 text-lg font-bold">
              <m.icon aria-hidden className="size-5 text-accent" />
              {m.label}
            </h2>
            <Suspense fallback={<Skeleton width="100%" className="h-32" />}>
              <def.Section value={value} />
            </Suspense>
          </section>
        ))
      )}
    </div>
  );
}

function NotValid({ what }: { what: string }) {
  return (
    <Panel>
      <EmptyState title={`Not a valid ${what}`} description="Check the link you followed." />
    </Panel>
  );
}

/** /:org/ip/<ip>: everything the products know about one IP address, plus its location. */
export function IpPage({ modules = allModules }: { modules?: ModuleDef[] }) {
  const ip = useParams().ip ?? "";
  const valid = validIp(ip);
  const [geo, setGeo] = useState<{ ip: string; loc: GeoLocation | null }>();
  useEffect(() => {
    if (!valid) return;
    const ac = new AbortController();
    geoLookup(ip, ac.signal).then(
      (loc) => setGeo({ ip, loc }),
      () => !ac.signal.aborted && setGeo({ ip, loc: null }),
    );
    return () => ac.abort();
  }, [ip, valid]);
  if (!valid) return <NotValid what="IP address" />;
  const loc = geo?.ip === ip ? geo.loc : undefined;
  const place = loc ? [loc.city, loc.region !== loc.city && loc.region, loc.country].filter(Boolean).join(", ") : "";
  const network = loc?.asOrg ? (loc.asn ? `${loc.asOrg} (AS${loc.asn})` : loc.asOrg) : loc?.asn ? `AS${loc.asn}` : "";
  return (
    <EntityPage
      kind="ip"
      value={ip}
      icon={<Network />}
      title={`IP ${ip}`}
      modules={modules}
      aiSummary={() => md.kv([["IP address", ip], ["Location", place], ["Network", network]])}
      summary={
        <Panel title="Summary">
          <div className="flex flex-col gap-3">
            <KeyValueList
              className="[overflow-wrap:anywhere]"
              items={[
                { key: "IP address", value: <Copyable value={ip} what="IP address" mono /> },
                {
                  key: "Location",
                  value: loc === undefined ? <Skeleton width="10rem" /> : place ? <span>{countryFlag(loc?.countryCode) && <span aria-hidden>{countryFlag(loc?.countryCode)} </span>}{place}</span> : "Unknown",
                },
                ...(network ? [{ key: "Network", value: network }] : []),
              ]}
            />
            {place && <GeoAttribution />}
          </div>
        </Panel>
      }
    />
  );
}

/** /:org/user/<id or email>: one end user of your apps across the products. */
export function UserPage({ modules = allModules }: { modules?: ModuleDef[] }) {
  const user = useParams().user ?? "";
  if (!validUser(user)) return <NotValid what="user" />;
  const email = user.includes("@");
  return (
    <EntityPage
      kind="user"
      value={user}
      icon={<UserRound />}
      title={`User ${user}`}
      modules={modules}
      aiSummary={() => md.kv([[email ? "Email" : "User ID", user]])}
      summary={
        <Panel title="Summary" description="A user of your apps, as your SDKs report them (user ID or email).">
          <KeyValueList className="[overflow-wrap:anywhere]" items={[{ key: email ? "Email" : "User ID", value: <Copyable value={user} what={email ? "email" : "user ID"} mono /> }]} />
        </Panel>
      }
    />
  );
}
