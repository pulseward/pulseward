import { Plug } from "lucide-react";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { useTenant } from "@/kernel/context";
import { SetupSteps, StepLink, type SetupStep } from "@/kernel/setup-guide";
import { modules } from "@/modules";
import { visibleModules, withFilters } from "./routing";
import { setupPrompt } from "./setup-prompt";
import { AllKeys } from "./connect-keys";
import { FinishSetup } from "./finish-setup";

/** /:org/connect (?project=): how to connect an app to every product the user may see, by AI assistant or by hand. */
export function ConnectPage() {
  const { org, project, can, moduleEnabled } = useTenant();
  const products = visibleModules(modules, can, moduleEnabled);
  const q = { project: project?.slug };
  const steps: SetupStep[] = [
    project
      ? { label: `Project ${project.name}`, description: <>The app sends its data to this project. Its API keys are in the <StepLink to={`/${org.slug}/${project.slug}/settings/keys`}>project settings</StepLink>.</> }
      : { label: "Pick or create a project for the app", description: <>One project per app, in the <StepLink to={`/${org.slug}/settings/projects`}>organization settings</StepLink>.</> },
    ...products.map((m) => ({
      label: `Connect ${m.label}`,
      description: (
        <>
          {m.description}{" "}
          <StepLink to={withFilters(`/${org.slug}/${m.id}${m.nav.some((n) => n.path === "connect") ? "/connect" : ""}`, q)}>Open its setup</StepLink>
        </>
      ),
    })),
    {
      label: "Optional: connect your assistant via MCP",
      description: <>With an <StepLink to="/account/tokens">API token</StepLink>, an AI assistant creates keys, imports monitors and sets alert rules here itself.</>,
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Connect" icon={<Plug />} />
      <Panel title={`Connect ${project ? project.name : "an app"} to Pulseward`} description="Every product you can see, set up by your AI assistant or by hand.">
        <SetupSteps
          steps={steps}
          prompt={products.some((m) => m.setupPrompt) ? () => setupPrompt(products, { origin: window.location.origin, org, project }) : undefined}
        />
      </Panel>
      <Panel
        title="Finish setup"
        description={project ? `What is still open in ${project.name}: data, a notification channel and the recommended alert rules.` : "Choose a project in the top bar to see what is still open."}
      >
        {project && <FinishSetup products={products} project={project} />}
      </Panel>
      {products.some((m) => m.ingest?.env) && (
        <Panel title="API keys for all products" description="Creates one key per product in one step and shows the app's .env. Keys stay separate per product: the DSN may be public, the others are secret.">
          <AllKeys products={products} />
        </Panel>
      )}
    </div>
  );
}
