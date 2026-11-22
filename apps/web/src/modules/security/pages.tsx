import { useEffect, useState } from "react";
import { Alert } from "@a31labs/rax/alert";
import { EmptyState } from "@a31labs/rax/empty-state";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { api, projectPath } from "@/kernel/api";
import { useTenant } from "@/kernel/context";

const notBuilt = <EmptyState title="Not built yet" description="Arrives in phase 3." />;

export function Placeholder({ title }: { title: string }) {
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={title} />
      {notBuilt}
    </div>
  );
}

type Overview = { module: string; project: string; environment: string | null };

/** Module home. Calls the module's own API (with the selected environment) to prove the round trip. */
export function Home() {
  const { org, project, environment } = useTenant();
  const [data, setData] = useState<Overview | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const ac = new AbortController();
    const query = environment ? `?env=${encodeURIComponent(environment)}` : "";
    api<Overview>(`${projectPath(org.slug, project!.slug)}/security/overview${query}`, { signal: ac.signal }).then(setData, (e: Error) => {
      if (!ac.signal.aborted) setError(e.message);
    });
    return () => ac.abort();
  }, [org.slug, project, environment]);

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Overview" />
      {error && <Alert tone="danger" title="Could not load the overview">{error}</Alert>}
      {data && (
        <KeyValueList
          items={[
            { key: "Module", value: data.module, mono: true },
            { key: "Project", value: data.project, mono: true },
            { key: "Environment", value: data.environment ?? "All environments" },
          ]}
        />
      )}
      {notBuilt}
    </div>
  );
}
