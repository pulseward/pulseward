// SPDX-License-Identifier: AGPL-3.0-only

import type { ModuleDef } from "@/kernel/module";

type Scope = { origin: string; org: { slug: string; name: string }; project: { slug: string; name: string } | null };

/** What to create in Pulseward per product before the assistant starts (products without an entry need nothing). */
const KEYS: Record<string, string> = {
  errors: "Errors: an ingest key (its DSN goes into the app) and, for source maps, an upload key (CI only)",
  observe: "Observe: an ingest key (server side only; the same key serves the OpenTelemetry Collector on your own servers)",
  security: "Security: an ingest key (server side only)",
  uptime: "Uptime: no key; the assistant writes a monitor file you import",
};

/** The rule every product part follows; kept in sync with `core/mcp/guide.md`. */
export const STANDARDS = `## Standard SDKs only

- **Errors**: the official Sentry SDK of each platform; only the DSN points to Pulseward. Pulseward stores errors, user feedback and CSP reports: do not enable Sentry tracing, Session Replay, profiling, Sentry Logs or metrics for it (accepted and silently dropped); existing Sentry Crons check-ins become pings of the Uptime heartbeat monitor of the same name (create those monitors; check-ins create them only in projects that switched that on).
- **Observe**: the official OpenTelemetry SDKs, auto-instrumentations and the OpenTelemetry Collector (also for servers and infrastructure); only the OTLP exporter points to Pulseward. Traces, logs and metrics go here, never through Sentry.
- **Uptime**: no SDK; checks come from Pulseward, scheduled jobs call their heartbeat URL (Sentry Crons check-ins sent through the Errors DSN reach the matching heartbeat monitor too).
- **Security** is the only product with its own SDK (\`@pulseward/security\`, Node.js) or, on other backends, its HTTP API.
- Never write a custom error reporter, telemetry client or exporter, and never vendor or fork an SDK.
- **Current docs, not memory**: SDK APIs, option names, package names and Collector components change between versions. Before writing setup code, read the current official documentation for the installed version, or for the latest stable one when installing: the platform's manual setup guide on docs.sentry.io; the language's page on opentelemetry.io/docs/languages, the OpenTelemetry Registry (opentelemetry.io/ecosystem/registry) for instrumentations, and the component READMEs in opentelemetry-collector-contrib. Without web access, read the installed package's README, types and CHANGELOG. Install current stable versions, not the ones you remember. If the docs and these guides disagree on an SDK API, follow the docs; on Pulseward facts (endpoints, env vars, headers, what is stored or dropped), follow these guides. Name every such difference in the report.`;

/** "Where parts meet" of the guide; kept in sync with `core/mcp/guide.md`. */
export const MEET = `   - Errors and Observe in one process: only one OpenTelemetry tracer provider. Sentry runs for errors only on top of the app's OpenTelemetry setup (the part's "Use Sentry for Error Monitoring Only" step), so error events carry the trace ID and link to their trace.
   - Errors and Observe use the same environment and release: Sentry \`environment\` = \`deployment.environment.name\`, Sentry \`release\` = \`service.version\`.
   - Scheduled jobs report to Uptime heartbeats, logs to Observe: replace Sentry Logs where the app used them; Sentry Crons may stay (their check-ins reach Uptime).
   - The health endpoint from Uptime stays reachable without sign-in: exclude it from auth, rate limits, the Security request guard and bot protection.
   - One commented block per product in \`.env.example\`.`;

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

${STANDARDS}

If the Pulseward MCP server is connected in your client (tools such as \`get_setup_guide\` and \`create_api_key\`), call \`get_setup_guide\` with the organization "${org.slug}"${project ? ` and the project "${project.slug}"` : ""} and follow it instead: it lets you create the keys, monitors and alert rules yourself. If it is not connected, offer once, before step 3, to connect it: the user opens ${origin}/${org.slug}/connect?way=mcp${project ? `&project=${project.slug}` : ""}, clicks "Create setup token" and runs the command shown there in their own terminal or adds it to the client config (never pasting the token into this chat), then restarts the client. If they decline, continue with the steps below.

## How to work

1. **Analyse once** (read only): stack, every runtime and process, deployment and public URLs, servers the repository manages, auth, logger, scheduled jobs (also those on the servers), and any existing Sentry, OpenTelemetry, security or monitoring code. Each part's step 1 lists what it needs; do them together.
2. **Propose a plan**: per product, what you would change in a few lines, and what you need from the user. Ask which products to set up (default: all; Security works with every backend: the SDK on Node.js, its HTTP API elsewhere) and wait for the answer.
3. **Tell the user what to create in Pulseward** before you start:
${keys}
   Environments in Pulseward (production, staging, ...) should match the environment names the app reports. Keys go into env vars or the deployment's secret store, never into committed files. Do not ask the user to paste secret keys into this chat; use placeholders in \`.env.example\`.
4. **One product at a time**, in the order below: its steps, its tests, its review (the part's "Review before reporting", run as in step 6), its report. Then pause for the user to review before the next. Keep each product's changes separate so they can be reviewed and committed one by one.
5. **Where parts meet**:
${MEET}
6. **Final review** (never skipped, also when only one product was set up or the user stops early): before the final report, review the whole change once, not product by product, as a separate pass: hand the complete diff and this guide to a reviewer subagent without your context if your client has one (a fresh reader catches what the author misses), else review it yourself as a reviewer would. Read the complete diff against the "Standard SDKs only" rule and each part's rules, check where the parts meet (one tracer provider, same environment and release, the health endpoint excluded everywhere), that no secret or real key is in a committed file, that \`.env.example\` holds one complete block per product, and that the app's lint, typecheck, tests and build pass without any Pulseward env var. Fix everything it finds, run the checks again, then report what was found and fixed (or that nothing was).
7. **Ask concretely**: whenever the user has to do something (create a key or token, import a file, copy a URL, enter a secret, set an env var, change a proxy or WAF), give exact steps: the link with the real organization and project slugs, what to click, what to enter, and what to give back to you. Never just "set it up in Pulseward". Values that are secrets (API keys, tokens, monitor passwords) go into env vars, the deployment's secret store or Pulseward itself, never into this chat.
8. **Final report**: everything the user still has to do, or has to look up, is in it: nothing only in a file you wrote, an earlier message or the diff. The reports of all parts, files you wrote outside the diff by path (an untracked env file with real values), the review's findings and fixes, then one checklist of what the user still does in Pulseward and the deployment: set each env var in each environment (name, and where its value is: the file you wrote it to or the Pulseward page), deploy the OpenTelemetry Collector on each server (if Observe's step 4 applies), import \`pulseward-monitors.json\` and copy the heartbeat push URLs (also into jobs on the servers), allow the Pulseward server's IP in bot protection or a WAF in front of the app, add notification channels (${origin}/${org.slug}/settings/notifications) and alert rules for each product, review Observe > Privacy, Errors > Privacy and Errors > Inbound filters, trigger each flow of the Security verification list and check that Security > Connect > Integration coverage shows it, set Security rules to Block once their data looks right.
   End the report with this block, filled in, as the last thing the user reads:
   **Finish in Pulseward**: open ${origin}/${org.slug}/connect?project=${project ? project.slug : "<project slug>"} → "Finish setup". It shows what is still open (data per product, a notification channel, the alert rules) and creates the recommended alert rules with one click. Optional: an alert can also start a coding agent (Claude Code, Grok Build, Codex or Gemini) that investigates new errors and opens a pull request, or assesses security findings. Add a channel of that type at ${origin}/${org.slug}/settings/notifications?edit=new; it shows the steps and the prompt. Or let me do it: under "AI assistant with MCP" on that page, create a setup token, run the command shown there in your terminal, restart me and say "finish the Pulseward setup".`;
  return [guide, ...parts.map((p, i) => `---\n\n**Part ${i + 1} of ${parts.length}: ${withPrompt[i]!.label}**\n\n${p.trim()}`)].join("\n\n") + "\n";
}
