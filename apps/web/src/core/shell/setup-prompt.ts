import type { ModuleDef } from "@/kernel/module";

type Scope = { origin: string; org: { slug: string; name: string }; project: { slug: string; name: string } | null };

/** What to create in Pulseward per product before the assistant starts (products without an entry need nothing). */
const KEYS: Record<string, string> = {
  errors: "Errors: an ingest key (its DSN goes into the app) and, for source maps, an upload key (CI only)",
  observe: "Observe: an ingest key (server side only)",
  security: "Security: an ingest key (server side only)",
  uptime: "Uptime: no key; the assistant writes a monitor file you import",
};

/**
 * A user-chosen name as a quoted one-liner, so it cannot add lines or instructions to the prompt:
 * control characters (incl. newlines) become spaces, whitespace collapses, quotes are dropped, max 80 chars.
 */
export function quoteName(name: string): string {
  // eslint-disable-next-line no-control-regex
  const clean = name.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029"\u201c\u201d]/g, " ").replace(/\s+/g, " ").trim();
  return `"${clean.length > 80 ? `${clean.slice(0, 79)}…` : clean}"`;
}

/**
 * The overview's "Copy AI setup prompt": a guide for a coding assistant working in the user's app,
 * followed by the integration prompt of each product the user may see, in module order.
 */
export async function setupPrompt(products: ModuleDef[], { origin, org, project }: Scope): Promise<string> {
  const withPrompt = products.filter((m) => m.setupPrompt);
  const parts = await Promise.all(withPrompt.map((m) => m.setupPrompt!(origin)));
  const where = project
    ? `the Pulseward project ${quoteName(project.name)} (organization ${quoteName(org.name)}). Its API keys: ${origin}/${org.slug}/${project.slug}/settings/keys, its environments: ${origin}/${org.slug}/${project.slug}/settings/environments`
    : `the organization ${quoteName(org.name)}. One Pulseward project per app: pick or create it at ${origin}/${org.slug}/settings/projects; its API keys and environments are in the project's settings`;
  const keys = withPrompt.map((m) => `   - ${KEYS[m.id] ?? `${m.label}: see its part`}`).join("\n");
  const names = withPrompt.map((m) => m.label).join(", ");
  const guide = `# Set up Pulseward for this app

You are a coding assistant working inside the user's application. Connect it to Pulseward (${origin}), a self-hosted platform for ${names}. The app goes into ${where}.

Below is one part per product, each a complete integration guide. Guide the user through the setup one product at a time.

If the Pulseward MCP server is connected in your client (tools such as \`get_setup_guide\` and \`create_api_key\`), call \`get_setup_guide\` with the organization "${org.slug}"${project ? ` and the project "${project.slug}"` : ""} and follow it instead: it lets you create the keys, monitors and alert rules yourself.

## How to work

1. **Analyse once** (read only): stack, every runtime and process, deployment and public URLs, auth, logger, scheduled jobs, and any existing Sentry, OpenTelemetry, security or monitoring code. Each part's step 1 lists what it needs; do them together.
2. **Propose a plan**: per product, what you would change in a few lines, and what you need from the user. Ask which products to set up (default: all; the Security SDK is for Node.js and Next.js apps) and wait for the answer.
3. **Tell the user what to create in Pulseward** before you start:
${keys}
   Environments in Pulseward (production, staging, ...) should match the environment names the app reports. Keys go into env vars or the deployment's secret store, never into committed files. Do not ask the user to paste secret keys into this chat; use placeholders in \`.env.example\`.
4. **One product at a time**, in the order below: its steps, its tests, its report. Then pause for the user to review before the next. Keep each product's changes separate so they can be reviewed and committed one by one.
5. **Where parts meet**:
   - Errors and Observe in one process: only one OpenTelemetry tracer provider (Sentry's \`skipOpenTelemetrySetup: true\` with the app's own setup).
   - The health endpoint from Uptime stays reachable without sign-in: exclude it from auth, rate limits and the Security request guard.
   - One commented block per product in \`.env.example\`.
6. **Final report**: the reports of all parts, then one checklist of what the user still does in Pulseward and the deployment: set the env vars in each environment, import \`pulseward-monitors.json\` and copy the heartbeat push URLs, add notification channels (${origin}/${org.slug}/settings/notifications) and alert rules, trigger each flow of the Security verification list and check that Security > Connect > Integration coverage shows it, switch Security to enforce mode once its data looks right.`;
  return [guide, ...parts.map((p, i) => `---\n\n**Part ${i + 1} of ${parts.length}: ${withPrompt[i]!.label}**\n\n${p.trim()}`)].join("\n\n") + "\n";
}
