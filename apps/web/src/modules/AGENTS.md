# Product modules (web)

How a product plugs into the dashboard: one `ModuleDef` per product in `<id>/index.tsx`, listed in `index.ts`. UI rules are in `apps/web/src/AGENTS.md`, the server half of the contract in `apps/server/modules/AGENTS.md`.

## Org-wide views

- `ModuleDef.orgWide: true` once every page works with `useTenant().project === null`; until then the shell shows "Select a project" for the module's pages.
- Call OrgWide routes (`orgPath()`) with `?project=<slug>` only when `project` is set, plus `env`. Links inside the module keep `project` and `env` in the query. Environments in the filter: the selected project's, or all projects' merged by slug when unfiltered.
- Mark per-project configuration pages with `nav[].project: true` (the shell asks for a project there; use `projectPath()` for their API) and every configuration page, alert rules too, with `nav[].settings: true` (listed under Configure).

## `ModuleDef`

- Basics: `viewPermission`, sidebar `nav`, `routes`, `orgWide`; optional: the fields below. Read tenant data via `useTenant()`, call the API via `api()`.
- `summary(org, signal, project?)`: one cheap OrgWide request (with `?project=` when given) returning `{items, setUp}`, for the product panel on the org and project overviews.
  - `items` are `{label, value, path, tone?, trend?, trendStart?, trendStep?}` figures, each `path` leading to the list of exactly the counted rows (the shell adds the project filter).
  - `trend` is the figure over its period; all trends of a panel share one area chart (`core/shell/product-chart.tsx`, lazy-loaded to keep Recharts out of the initial bundle); `trendStart` ISO + `trendStep` seconds give it a time axis.
  - `tone` `danger`/`warn` colours a figure above 0; a panel without trends whose figures all carry a tone (incl. `ok`) shows their shares as one bar.
  - `setUp` says whether the product ever received data in the scope (any time and environment; the overview APIs of Errors, Observe and Security return it as `setUp`, Uptime: any monitor). Only then do the panel and the module's overview page drop the setup overlay, so an empty time range never shows the setup.
- `SummaryView` (lazy, about 140px) replaces chart and bar with the product's own picture. Uptime: up to 5 monitors as rows with their recent checks, more as status squares, problems first and named, in sections "<project>" and "<project> - <group>" (`summarySections`; the project left out with a project filter).
- `alerts` (`{permission, recommended, has(org, project), create(org, project, channels)}`): the product's recommended alert rule for "Finish setup". Errors: new issue + regression; Observe: request error rate (spans with `spanKind=server,consumer`) above 5% over 5 minutes; Uptime: the project's rule; Security: high findings opened or escalated. Keep `core/mcp/guide.md` in sync.
- `channelDefaults`: Organization settings > Notifications offers it as a checkbox when creating a channel, to holders of its `permission`, and calls `apply(org, channelId)`. Uptime adds the channel to its org default rule, so monitors on default channels use it at once unless their project has its own rule.
- `ingest.env`: lazy `.env` lines of a new key, from the Connect page's snippets.
- `lookup`: quick menu IDs it opens, e.g. Errors short IDs of visible projects, Observe trace IDs.
- `publicRoutes`: top-level pages without session or TenantCtx, e.g. `/status/:slug`; their first segment must be a reserved org slug.
- `inbox` (see the Inbox in `core/shell/AGENTS.md`), `entities` and `setupPrompt` (both below).

## Disabled products

Set in org settings > General > Products and project settings > General > Products.

- The rule lives in `core/shell/routing.ts` `moduleEnabled`: off when the org disables it; with a project selected or on its overview/settings, off when that project disables it; unfiltered, off only when every project of the org disables it, so its data from disabled projects stays visible there.
- It is applied through `visibleModules(modules, can, moduleEnabled)`, the one filter for top-bar picker, sidebar, overview panels, entity sections and setup prompt (plus the project cards' shortcuts and the API key module choice). List products anywhere new through `visibleModules`. Exceptions list every module: settings showing configuration, the Products panels and Organization settings > Projects' Products column, that column filtered by `moduleEnabled` for that project.
- A disabled product's URL renders `core/shell/disabled.tsx`, except when only the selected project disables it (e.g. after switching projects): then `frame.tsx` redirects to that project's overview.
- Only hiding: the server never blocks a disabled module.

## URLs

- Product views `/:org/<id>/...?project=<slug>&env=<env>` (no `project` = all projects the user may see), org overview `/:org`, project overview `/:org/:project`, org settings `/:org/settings`, project settings `/:org/:project/settings`.
- Old `/:org/:project/<id>/...` links redirect to `/:org/<id>/...?project=:project`; Errors turns an old numeric issue URL into its short ID.

## Entity pages

- Subjects spanning modules (an IP, an end user of the monitored apps) have a core page (`/:org/ip/<ip>`, `/:org/user/<id or email>`) with a header, copy, Copy for AI and a shell summary (IP: location/ASN via `/api/v1/geoip?ip=`).
- Each module adds a section from its own APIs through `ModuleDef.entities.{ip,user}` = `{Section, markdown?}` (lazy-load `Section`; `markdown(ctx)` returns a `## <Module>` part for the page's Copy for AI). The shell renders the sections of the modules the user may see, in module order.
- Release pages stay in Errors (`/:org/errors/releases/<version>`).
- Link every IP and user shown anywhere with `entityHref(org, kind, value)` (keep the copy button); a value only known as a hash (Security) links to the module's own profile.

## Connect pages and integration prompts

- Every product has a Connect page (`/:org/<id>/connect`, works without a project) with one skeleton: header; "1. key/endpoint" panel (`ConnectKey` where the product has keys) with a `.env` block of exactly what to set (filled with the created key); numbered snippet panels (rax `Tabs`, 3-5 platforms); then an `AiPromptPanel` (copy button only).
- That panel copies the integration prompt for a coding assistant in the user's app: `modules/<id>/INTEGRATION_PROMPT.md` with `{{ORIGIN}}` for Errors, Observe and Uptime, the SDK's shipped prompt with `{{ENDPOINT}}` for Security. The shell gets it as `ModuleDef.setupPrompt(origin)` (lazy).
- When a product's ingest, env vars or setup changes, update its prompt and Connect page in the same commit. Observe's prompt step 4 (servers and infrastructure: Collector config, compose service, Traefik, Kubernetes) mirrors the Connect page's host tabs (`modules/observe/connect.tsx` `snippets`): change both together.
- Rule every prompt follows: official Sentry SDK for Errors, official OpenTelemetry SDKs and Collector for Observe, the own SDK only for Security. Sentry tracing, Logs and metrics are dropped, their data goes to Observe; Crons check-ins reach Uptime heartbeats through the Errors DSN. It heads the setup guide as `STANDARDS` in `core/shell/setup-prompt.ts` and in `core/mcp/guide.md`, like "Where parts meet" (`MEET`): change both together.
- Each prompt has a "Pulseward MCP" paragraph: with the MCP tools connected, the assistant offers to do that product's Pulseward side itself (keys; Uptime: import the monitor file, read push URLs, alert rule) and asks before doing it.
- The overviews' "Copy AI setup prompt" button (`core/shell/setup-prompt.ts`) copies a guide (analyse once, plan, keys to create with links, one product at a time, where the parts meet, final checklist) followed by the prompts of the products the user may see. Org and project names go in quoted, one line, max 80 chars (`quoteName`). It and "Connect via MCP" show only while no visible product panel has data; afterwards each panel still without data offers "Set up with AI" next to "Start setup" (the same guide for that product alone).
- The web build emits the prompts as `prompts/<module>.md` (Vite plugin `integrationPrompts` in `apps/web/vite.config.ts`), which the MCP tool `get_setup_guide` serves after `core/mcp/guide.md`.
