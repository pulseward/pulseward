# Pulseward

Self-hosted developer operations platform: error tracking (works with the official Sentry SDKs), observability (an OTLP backend and UI), application security detection and response, and uptime monitoring in one Go binary on Postgres.

## Stack

- **Backend**: Go 1.27, one module (`github.com/pulseward/pulseward`) at the repo root. Stdlib `net/http` `ServeMux` behind `kernel.Router`, no router library. Logging with stdlib `log/slog` (JSON).
- **Database**: PostgreSQL 19 via `pgx/v5` (`pgxpool`). No ORM, no query builder. No Redis, Kafka, ClickHouse or other infrastructure in the core.
- **Jobs**: River (Postgres-backed) when the first job arrives. Uptime checks get their own Go scheduler; ingestion never becomes one job per event.
- **Frontend**: React 19 + TypeScript 6 + Vite 8 + React Router 8 (library mode), SPA embedded into the Go binary. pnpm only, do not use npm or yarn.
- **UI**: `@a31labs/rax` design system (rules: `apps/web/node_modules/@a31labs/rax/DESIGN.md`, read it before building UI) + Tailwind CSS v4 for layout. Icons: `lucide-react` only (one exception: the GitHub mark in the sidebar footer, `core/shell/about.tsx`, as lucide has no brand icons).
- **Testing**: `go test` (tests needing Postgres use the database of `DATABASE_URL` with `_test` appended (`internal/dbtest`, created on first use) and skip when `DATABASE_URL` is unset), Vitest (config in `apps/web/vite.config.ts`: `testTimeout` 15 s, above the page tests' `asyncUtilTimeout` of 5 s; `maxWorkers` 50%, since one worker per core makes those waits time out under load), Playwright for e2e.

## Design Principles

- **Modules are independent**: several people and agents build modules in parallel. A module is self-contained (Go package, schema, migrations, permissions, routes, UI) and talks to others only through `apps/server/kernel` and `apps/web/src/kernel`. If a change needs another module's internals, the kernel is missing something: raise it, do not reach across.
- **Open protocols in, our UI out**: apps keep the official Sentry SDK (only the DSN points at Pulseward) and the official OpenTelemetry SDKs (OTLP). Never build our own error or telemetry SDK. The only own SDK is the security SDK, which detects and blocks locally in the app and reports to the platform.
- **One binary, one database**: everything runs in one process on one Postgres. Split out only when measured load requires it.
- **Bounded everything**: buffers, queues and in-memory windows have hard caps. Acknowledge ingestion only after the promised persistence.
- **Secure by default**: deny unless allowed, security actions opt-in and audited, a detection alone never justifies an irreversible action.

## Architecture

A map. The details (routes, tables, limits, gotchas) live in seven nested files; read the matching one before changing code there. Claude Code loads it through the `AGENTS.md` in or above the directory you touch (directories of another tree import it with `@`); other tools read it from this table.

| Detail file | Covers |
|---|---|
| `apps/server/core/AGENTS.md` | server platform: `apps/server/kernel`, `apps/server/core/*` (not `mcp`), `apps/server/internal` |
| `apps/server/core/mcp/AGENTS.md` | MCP, API reference, OpenAPI, version route (the platform file loads with it) |
| `apps/web/src/AGENTS.md` | web platform: UI conventions, `apps/web/src/kernel`, `apps/web/src/core/shell` |
| `apps/server/modules/<id>/AGENTS.md` | one per product (`errors`, `observe`, `security`, `uptime`), server and web; Security includes `packages/security-sdk` |

- `apps/server/kernel` - the contract between modules: `Module`, `Router` (authentication, CSRF, tenant resolution, permission check), `Permission`/`Registry`/`Role`, `Auditor`, context helpers (`Principal`/`Org`/`Project`), JSON errors, and the shared services in `Deps` (`Mail`, `Notify`, `UserNotify`, `Usage`, `KeyActivity`, `HostClaimer`). Changing it touches every module: keep changes additive and small.
- `apps/server/core/auth` - users, sessions, passwords, OAuth/OIDC, 2FA, email verification, personal API tokens (`pwt_`), instance admin API. Implements `kernel.Authenticator`. `startSession` is the one gate refusing disabled users.
- `apps/server/core/tenancy` - orgs, projects, environments, memberships, roles, grants, invitations, project API keys. Implements `kernel.Tenancy` (incl. `Can`, the single permission check) and `kernel.KeyAuthenticator`.
- `apps/server/core/audit` - audit log storage and API. Implements `kernel.Auditor`.
- `apps/server/core/mail` - SMTP email with a sealed outbox. Implements `kernel.Mailer` (`Deps.Mail`). `Enabled()` changes at runtime: check it per request.
- `apps/server/core/notify` - org notification channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn, Email, PagerDuty, ntfy, Telegram), delivery outbox, all formatting, silences. Implements `kernel.Notifier` (`Deps.Notify`).
- `apps/server/core/notifications` - personal in-app notifications (bell, Account > Notifications). Implements `kernel.UserNotifier` (`Deps.UserNotify`).
- `apps/server/core/usage` - usage metering, per-org quotas and retention. Implements `kernel.Usage` (`Deps.Usage`).
- `apps/server/core/mcp` - MCP endpoint `POST /mcp` (tools call the API in-process with the caller's token), `/api/v1/reference`, `/api/v1/openapi.json`, `/api/v1/version`. No schema, no permissions.
- `apps/server/modules/<id>` - product modules: `errors`, `observe`, `security`, `uptime`.
- `packages/security-sdk` - `@pulseward/security`, the only own SDK (TypeScript, no runtime deps, MIT). Its wire types mirror the Security module.
- `apps/server/cmd/pulseward` - wiring: core first, then product modules, one `p.Add(...)` line each. The server (`newServer`) speaks HTTP/1.1 and cleartext HTTP/2 (`http.Server.Protocols`, h2c with prior knowledge) for gRPC clients.
- `apps/server/internal` - shared plumbing without module knowledge: `config`, `db`, `httpserver`, `webui` (embedded dashboard, custom hosts), `partition` (day partitions, per-org retention), `ratelimit`, `comments`, `update` (the only outbound request to the project), `clientinfo` (GeoIP, user agent), `safehttp` (SSRF guard), `password` (argon2id), `redact` (privacy rules at ingest: dropped keys, masks), `dbtest`.
- `apps/web/src/kernel` - frontend contract: `api()`, `ModuleDef`, `useTenant()`/`useSession()`, data hooks, copy, Copy for AI, channel picker, time range, setup overlays, MCP helpers.
- `apps/web/src/core/shell` - layout, rail and subnav, overviews, Connect, Inbox, entity pages, quick menu, router assembly (`src/app.tsx`).
- `apps/web/src/core/usage` - usage UI (`page.tsx` `UsagePage` mounted by core/settings' routes at `/:org/settings/usage`, `project.tsx` `UsageProjectPage` at `/:org/settings/usage/:project`, `banner.tsx` `UsageBanner` on the org overview, `admin.tsx` `OrgLimitsTable` on the instance admin page, `lib.ts`).
- `apps/web/src/core/auth`, `apps/web/src/core/settings` - auth/account pages and org/project settings, exposed only through their `routes.tsx`. An account page is listed twice: the tabs in `core/auth/account/layout.tsx` and `accountNav` in `core/shell/account-nav.ts` (sidebar and quick menu); add new pages to both (the instance admin page: `accountPages(instanceAdmin)` there).
- `apps/web/src/modules/<id>` - product module UI, one `ModuleDef` in `index.tsx`, listed in `src/modules/index.ts`.

### Module contract

- **Server**: implement `kernel.Module` (`Info`, `Migrations`, `Permissions`, `Register`), optionally `kernel.Runner` for background work.
- **Schema**: the first migration runs `CREATE SCHEMA <id>`; every table is schema-qualified. Never read or write another module's schema. Only foreign keys to `auth.users`, `tenancy.organizations`, `tenancy.projects`, `tenancy.environments` may cross schemas.
- **Product views are org-wide**: a product shows the whole organization; the project is a filter. Data routes use `OrgWide(...)` (`/api/v1/orgs/{org}/<id>/...`, project-scoped permission; the handler filters with `kernel.ProjectIDs(ctx)`, which already holds only the projects the user may see with that permission, narrowed by `?project=<slug>`, repeatable). Rows from several projects carry their project slug (map `project_id` to the slug with `kernel.ProjectSlugs(ctx)`, built from `kernel.ProjectsFrom`; never read `tenancy` tables). An entity addressed by URL names its project in its key, like Errors' short IDs `<PROJECT>-<n>` (`/issues/WEB-42`, resolved among `ProjectsFrom`, so hidden projects answer 404; see `modules/errors/scope.go`); other numbered entities use `kernel.ShortID`/`ResolveShortID` with a tag (`WEB-SEC-12` findings, `WEB-INC-7` incidents: a per-project counter table, the number taken only when a row is really inserted, routes accept the UUID too). Write routes are OrgWide too: the router narrows to projects where the user holds the route's permission, so bulk actions skip the rest. `Project(...)` routes stay for per-project configuration (alerts, source maps, settings, keys).
- **Routes**: only through `kernel.Router`: `Project(...)` for project data, `Org(...)` for org-wide, `User(...)` for signed-in (session only: API tokens get 403 `token_not_allowed`), `UserOrToken(...)` for signed-in routes a token may call whatever its scopes (only `GET /orgs` so far; never account or token management), `Public(...)`, `PublicOrUser(...)` (GET: `Public` plus the signed-in user, if any; the handler decides with `Tenancy.Can`), `Ingest(...)`/`IngestWith(...)` for API-key ingestion, `IngestAt(...)` for ingest keys at an absolute path (clients that cannot add a prefix, e.g. gRPC's `/<package>.<Service>/<Method>`; no CORS), `PublicAt(...)` for unauthenticated absolute paths of third-party URL layouts (Uptime Kuma's `/api/push/{token}`; the handler authorizes, e.g. by a token in the path). A project API key is issued for one module and kind and only opens that module's routes of that kind: `ingest` keys (may be public, e.g. a DSN) for `Ingest`/`IngestWith`/`IngestAt`, secret `upload` keys for `Upload` (artifacts such as source maps) and `UploadAt` (absolute paths for third-party tools, e.g. sentry-cli's `/api/0/...`); ingest routes allow any origin (no cookies involved). The web `ModuleDef.ingest` makes the module selectable when creating keys. Every `Org`/`Project` route names a permission; the router rejects unregistered ones at startup. `Org`/`Project`/`OrgWide`/`UserOrToken` routes accept personal API tokens and are recorded in the route catalog (`Platform.Routes()`, shown to MCP clients), so every product route is part of the public API: keep request and response shapes stable and 422 field messages helpful.
- **Permissions**: keys `<id>.<area>.<verb>` (`security.findings.view`), declared with scope, label and `MinRole`. Persisted: only ever add, never rename. Every module declares `<id>.overview.view` (`MinRole: viewer`), the permission to see the product.
- **Usage and quotas**: an ingest handler calls `Deps.Usage.Admit(org, <id>)` before it reads or stores anything (refused: 429 `quota_exceeded`, `Retry-After`, nothing stored) and `Deps.Usage.Record(...)` after the commit for what it accepted; its retention housekeeping also applies `Deps.Usage.Retention` (shorter per-org retention) to those projects only. Retention per org = min(org value, the module's global `PULSEWARD_*_RETENTION_DAYS`). A module storing per-project data implements `kernel.Storer` (`storage.go`, a `[]partition.Data` list) so the usage page lists and deletes it: add a kind there with each new data table.
- **Personal notifications**: to tell specific users (an assignee, a mentioned member) call `Deps.UserNotify.NotifyUsers(ctx, &org, users, kernel.Category..., n)` after commit (nil-check `Deps.UserNotify`; set `Source`, `Event`, a one-line `Title`, `URL`, `Project` and a `DedupKey` per subject); core/notifications checks the view permission and skips the actor. Keep the module side in a small `inbox.go` with one-line call sites.
- **Notifications**: modules never deliver alerts themselves. An org defines notification channels once (core/notify: Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn, Email, PagerDuty, ntfy, Telegram); alert rules store channel IDs and call `Deps.Notify.Notify(ctx, org, channelIDs, kernel.Notification{...})` after commit (it only enqueues; unknown, foreign and disabled channels are skipped); validate IDs with `ValidChannels` when saving a rule (422 field error); the web picks them with the kernel's `ChannelPicker` (`useChannels`), which links to `/:org/settings/notifications?edit=new` when an org has none (`NoChannels` for the page). Set `Source` (module ID), `Event` (`<entity>.<what>`), `Severity`, a one-line `Title`, a short `Body`, an absolute dashboard `URL` (`PULSEWARD_BASE_URL`), `Fields`, `Project` and `Data` (structured subject, no secrets). Name the generic target "Generic webhook" everywhere (type key `webhook`; the old Errors key `generic` exists only in the legacy migration).
  - The Generic webhook and Alphorn bodies, headers and signature are specified in `apps/server/core/AGENTS.md` (`core/notify`); keep `core/notify/testdata` golden files in step.
- **Audit**: every state change by a user (config, permissions, keys, security actions) calls `Deps.Audit.Record` with `Action: "<id>.<entity>.<verb_past>"`. Routine triage (issue status, assignee, own comments) is not audited; irreversible or moderating actions are (deletes, merges, deleting someone else's comment).
- **Other users in module data** (assignees, comment authors): a module that needs user names or another user's permission gets `kernel.Directory` and `kernel.Tenancy` through a setter wired in `cmd/pulseward` (see `errors.Module.SetCore`). Show them as `kernel.Person` (web: `Person` in `kernel/format.ts`): id, name and avatar only, never the email (viewers cannot list members), and as a former member without name when `Tenancy.Can` says they lost access to the project.
- **Entity pages**: subjects spanning modules (an IP, an end user of your apps) have a core page (`/:org/ip/<ip>`, `/:org/user/<id or email>`) with a header, copy, Copy for AI and a shell summary (IP: location/ASN via `/api/v1/geoip?ip=`). Each module adds a section from its own APIs through `ModuleDef.entities.{ip,user}` = `{Section, markdown?}` (lazy-load `Section`; `markdown(ctx)` returns a `## <Module>` part for the page's Copy for AI); the shell renders the sections of the modules the user may see, in module order. Release pages stay in Errors (`/:org/errors/releases/<version>`). Link every IP and user shown anywhere with `entityHref(org, kind, value)` (keep the copy button); a value only known as a hash (Security) links to the module's own profile.
- **URLs**: dashboard product views `/:org/<id>/...?project=<slug>&env=<env>` (no `project` = all projects the user may see), entity pages `/:org/ip/<ip>` and `/:org/user/<id or email>`, org overview `/:org`, project overview `/:org/:project`, org settings `/:org/settings`, project settings `/:org/:project/settings`. Old `/:org/:project/<id>/...` links redirect to `/:org/<id>/...?project=:project`; Errors turns an old numeric issue URL into its short ID. API `/api/v1/orgs/{org}/<id>/...` (OrgWide) and `/api/v1/orgs/{org}/projects/{project}/<id>/...` (Project), ingestion `/ingest/<id>/...`. Environments in the filter: the selected project's, or all projects' merged by slug when unfiltered.

### Access model

Every org member holds one predefined role (`viewer` < `member` < `admin` < `owner`); a permission's `MinRole` decides which roles hold it by default, `owner` holds everything. On top, individual permissions can be granted org-wide or for one project. Grants only add, never remove. A personal API token acts as its user narrowed by its scopes and optional org (`Principal.TokenAllows` inside `Can`/`ProjectsWith`), never more. `Tenancy.Can` is the one check; the client mirrors it in `useTenant().can` for hiding UI only. Non-members and missing permissions both get 404. Org session policies are enforced inside `Can`/`ProjectsWith` for members: `require_two_factor` (403 `two_factor_required`; the session must have passed 2FA) and `allowed_sign_in` (methods `password` or a provider ID, matched against `Principal.Method` = the session's `auth.sessions.method`; 403 `sign_in_method_required`). Changing these policies needs `tenancy.org.security` (owners by default), and only to a policy the caller's own session meets. An API token never hands out or acts on a role beyond its scopes (`tokenCovers` in role changes, removals, invitations); invitations above the caller's role can neither be revoked nor replaced; demoting or removing a member deletes the grants they issued that their new role does not hold (`dropIssuedGrants`). `allowed_email_domains` restricts invitations (checked at creation and acceptance).

## Conventions

- **UI**: the UI conventions (rax components, styling, dark mode, state, forms, path alias, actionable values, lists and tables, Copy for AI, `ModuleDef`) are in `apps/web/src/AGENTS.md`.
- **Go errors**: return `*kernel.APIError` (`kernel.Errorf`, `kernel.Invalid`) for client errors; wrap others with `fmt.Errorf("context: %w", err)`; the router logs nothing for you, log unexpected errors once.
- **Logging**: `slog` only. Never log secrets, API keys, session tokens, passwords, TOTP secrets, OAuth codes, raw IPs, emails or payload bodies. Log identifiers.
- **Validation**: at the HTTP boundary (size limit first, then shape, `kernel.DecodeJSON`); trust types inside.
- **Multi-tenancy**: every query on tenant data filters by the org/project from `kernel.OrgFrom`/`ProjectFrom`, never by IDs from the request body. Each tenant-scoped endpoint gets a test proving another tenant's data is not reachable.
- **Secrets at rest**: hash tokens (sessions, API keys, invitations, recovery codes) with SHA-256, store passwords with argon2id, encrypt reversible secrets (TOTP, OAuth client secrets) with AES-GCM under `PULSEWARD_SECRET_KEY`.
- **SSRF**: outbound requests built from user input go through one shared guard (`internal/safehttp`) rejecting private, loopback and link-local targets. `safehttp.New(Options)` adds redirects (every hop re-checked), timeouts and the private opt-in; `safehttp.Dialer` guards non-HTTP connections.
- **i18n**: English only. All docs and code in English.
- **Environment variables**: `.env.example` lists every variable; update it with each new one.
- **Dependencies**: ask before adding any Go module or npm package.
- **Schema changes**: new migration files only; never edit a shipped migration.
- **Git**: never commit plans, specs or design docs. They stay local (see `.gitignore`).
- **License and contributions**: server and dashboard `AGPL-3.0-only`, `packages/security-sdk` MIT; copyright holder Armin Reiter (`NOTICE`, README, SDK `LICENSE`; the AGPL `LICENSE` text stays unchanged). External contributions need the CLA (`CLA.md`, draft pending legal review; signed through the CLA Assistant GitHub app, setup in `CONTRIBUTING.md`). README screenshots live in `docs/images/` as WebP pairs `<name>-light.webp`/`<name>-dark.webp` shown with `<picture>`. Every Go/TS/JS source file starts with `// SPDX-License-Identifier: AGPL-3.0-only` (`MIT` in `packages/security-sdk`) and a blank line (in Go it would otherwise become the package doc); shipped SQL migrations carry none. `scripts/check-licenses.mjs` (part of `pnpm run lint`) enforces the headers and an allowlist of npm dependency licenses; CI job `deps` checks Go module licenses (go-licenses, same allowlist), `govulncheck` and `pnpm audit --prod`.
- **Docs**: user docs live in `docs/` (`index.md`, `getting-started/`, `connect/`, `ai/`, `operations/`, `reference/`, plus `operations.md`), each page with frontmatter `title`, `description` (optional `label`, `order`); the website (`pulseward.dev/docs/`, repo `pulseward-website`) copies them with its `scripts/sync-docs.mjs` and builds `llms-full.txt` from them, so link between pages with relative `.md` links. Files without that frontmatter (`releasing.md`, `dockerhub.md`, plans) stay internal. A change to env vars, setup, ingest or a user-visible workflow updates the page in the same commit; `TestConfigurationDocs` (`internal/config`) fails when a variable of `.env.example` is missing from `docs/operations/configuration.md`.
- **Wording**: no text in the repo says Pulseward rebuilds, clones or replaces another tool or aims to match its feature set; factual compatibility is fine ("works with the official Sentry SDKs", "OTLP backend", "imports Uptime Kuma backups", "Uptime Kuma push URLs work"). Shipped migration comments stay as they are.
- **Keep AGENTS.md current**: a change to architecture, the module contract, conventions, env vars, commands or a non-obvious gotcha updates the matching `AGENTS.md` in the same commit: this file for cross-cutting rules, the detail file (table under Architecture) for its area. Never repeat a rule at two levels. Keep to these seven detail files: a new area joins the closest one; a directory that needs one from another tree gets an `AGENTS.md` importing it (`@<relative path>`). They are the map for the next session and every agent; stale entries are bugs.
- **Integration prompts**: every product has a Connect page (`/:org/<id>/connect`, works without a project) with one skeleton: header, "1. key/endpoint" panel (`ConnectKey` where the product has keys) with a `.env` block of exactly what to set (filled with the created key), numbered snippet panels (rax `Tabs`, 3-5 platforms), then an `AiPromptPanel` (copy button only) for its integration prompt for a coding assistant in the user's app (Errors, Observe, Uptime: `modules/<id>/INTEGRATION_PROMPT.md` with `{{ORIGIN}}`; Security: the SDK's shipped prompt with `{{ENDPOINT}}`), exposed to the shell as `ModuleDef.setupPrompt(origin)` (lazy). The org and project overviews' "Copy AI setup prompt" button (`core/shell/setup-prompt.ts`) copies a guide (analyse once, plan, keys to create with links, one product at a time, where the parts meet, final checklist) followed by the prompts of the products the user may see (org and project names go in quoted, one line, max 80 chars: `quoteName`); it and "Connect via MCP" show only while no visible product panel has data. Afterwards each panel still without data offers "Set up with AI" next to "Start setup" (the same guide for that product alone). Each product prompt has a "Pulseward MCP" paragraph: with the MCP tools connected, the assistant offers to do that product's Pulseward side itself (keys; Uptime: import the monitor file, read push URLs, alert rule) and asks before doing it. When a product's ingest, env vars or setup changes, update its prompt in the same commit. The rule every prompt follows (official Sentry SDK for Errors, official OpenTelemetry SDKs and Collector for Observe, the own SDK only for Security; Sentry tracing, Logs and metrics are dropped, their data goes to Observe; Crons check-ins reach Uptime heartbeats through the Errors DSN) heads the guide as `STANDARDS` in `core/shell/setup-prompt.ts` and in `core/mcp/guide.md`, like "Where parts meet" (`MEET`): change both together. Observe's prompt step 4 (servers and infrastructure: Collector config, compose service, Traefik, Kubernetes) mirrors the Connect page's host tabs (`modules/observe/connect.tsx` `snippets`): change both together. The web build also emits them as `prompts/<module>.md` (Vite plugin `integrationPrompts` in `apps/web/vite.config.ts`: every `src/modules/*/INTEGRATION_PROMPT.md` plus the SDK's for Security), which the MCP tool `get_setup_guide` serves after `core/mcp/guide.md` (the MCP workflow: the assistant creates keys, imports monitors and sets alert rules itself).

### Keep in sync

Pairs no compiler connects. Change both sides in the same commit. "Test" names what fails when they drift; rows without one rely on you.

| Side A | Side B | Test |
|---|---|---|
| `packages/security-sdk/package.json` version | SDK `src/version.ts`, server `sdkLatest` (`modules/security/sdk.go`) | `version.test.ts`, `TestSDKLatest` |
| SDK event and policy types, `deriveOutcome`/`isFailedAuth`/`isProbing` and the `adaptive_probing` counting (`client.ts`), `DEFAULT_RULES` | `modules/security` `model.go`/`ingest.go`, `deriveOutcome`/`failedAuth`/`probingEvent`, `probingSQL`/`scannerSQL` and `adaptive_probing` (`detect.go`), `sdkRules` | - |
| SDK `src/agents.ts` `AI_AGENTS`/`AGENT_CATEGORIES` | `modules/security/agents.go`, web `modules/security/types.ts` `AGENT_CATEGORIES` | `TestAgentsMatchSDK` (Go side only) |
| `modules/security` `coverageChecks` | Connect page `CoveragePanel`, the SDK's `INTEGRATION_PROMPT.md` verification list | - |
| `core/mcp` `setupRequest`/`fixRequest`/`analyzeRequest`/`checkRequest` | web `kernel/mcp.ts` `mcpSetupPrompt`/`mcpFixRequest`/`mcpAnalyzeRequest`/`mcpCheckRequest` | `TestRequestsGolden` (`testdata/requests.json`), `kernel/mcp.test.ts` |
| `STANDARDS`, `MEET` in `core/shell/setup-prompt.ts` | `core/mcp/guide.md` | `kernel/mcp.test.ts` |
| `core/mcp` `targetRe` | web `kernel/mcp.ts` `mcpTarget` | `kernel/mcp.test.ts` (accepted cases only) |
| `core/mcp` prompt argument order | web `kernel/mcp.ts` `mcpCommand` | - |
| `core/mcp` `create_api_key` `connection` | web `ModuleDef.ingest.connection` | - |
| `core/mcp/debug.md` (read and triage routes, "Check for open work") | the products' routes, the Inbox (`core/shell/inbox.tsx`) | - |
| `core/mcp/guide.md` step 3 and recommended rules | `SETUP_SCOPES` (`core/auth/account/scopes.ts`), every `ModuleDef.alerts` | - |
| `modules/errors` `search.go` | `search-help.tsx` `SEARCH_SYNTAX` | - |
| `modules/observe/INTEGRATION_PROMPT.md` step 4 | `modules/observe/connect.tsx` `snippets` | - |
| A product's ingest, env vars or setup | its `INTEGRATION_PROMPT.md` (Security: the SDK's) and Connect page | - |
| `core/notify/testdata/{alphorn,webhook}.json` | Alphorn's test fixture (other repo) | golden files here only |
| `.env.example` | `docs/operations/configuration.md` | `TestConfigurationDocs` |
| `internal/clientinfo` `Info` | web `kernel/geo.tsx` `GeoLocation`/`ClientInfo` | - |
| `compose.yaml` services and variables | `compose.coolify.yaml`, `deploy/railway/README.md`, `docs/operations.md`, `docs/dockerhub.md` | - |
| OCI labels in `release.yml` | the Dockerfile's `LABEL` | - |
| Commands below | `CONTRIBUTING.md` | - |

### Commands

- `pnpm run server:dev` - Go server on `:8080` (export `.env` first: `set -a; . ./.env; set +a`).
- `pulseward admin promote <email>` / `pulseward admin reset [--disable-2fa] <email>` - account recovery from the server's shell (Docker: `docker compose exec pulseward docker-entrypoint.sh admin ...`); reset prints a one-time link and keeps 2FA unless `--disable-2fa` (`docs/operations.md`).
- `pnpm run db:migrate` - exports `.env`, creates the `DATABASE_URL` database if missing, applies all migrations and exits (`pulseward migrate`; also for deploys before starting). The server itself migrates on start too but fails on a missing database, so a mistyped URL never starts on an empty one.
- `pnpm run dev` - Vite on `PULSEWARD_DEV_PORT` (default `:5173`), proxies `/api`, `/ingest`, `/healthz`, `/readyz` to the port of `PULSEWARD_ADDR` (default `:8080`; `PULSEWARD_API` overrides).
- `pnpm run dev:all` - exports `.env`, then runs the Go server and Vite together (Ctrl-C stops both).
- `pnpm run dev:restart` - kills whatever listens on the ports of `PULSEWARD_ADDR` and `PULSEWARD_DEV_PORT` (`fuser -k`), then `dev:all`.
- `pnpm run build` - workspace builds (the security SDK's `dist/`, then the web build into the embed dir), then `dist/pulseward` (version from `git describe`; `pulseward version` prints it). Operator docs: `docs/operations.md` (backup incl. the secret key, restore, upgrade, retention, proxy; verify its commands against `compose.yaml` when that changes), `SECURITY.md`, `CHANGELOG.md` (Keep a Changelog, add user-facing changes under `Unreleased`). Contributor docs: `CONTRIBUTING.md` (setup, PR rules; keep its commands in sync with this section), `CODE_OF_CONDUCT.md`, `.github/ISSUE_TEMPLATE/`, `.github/pull_request_template.md`.
- `pnpm run check` - lint (`scripts/check-licenses.mjs`, eslint, `go vet`), typecheck, tests, build. Run before reporting work as done. Go tests share one test database, so run them with `go test -p 1 ./...` (packages one at a time).
- `gofmt -l .` must print nothing.
- `go run ./apps/server/cmd/loadtest -mode logs|spans|errors|errors-storm -key <ingest key> -workers 1,8,32` - closed-loop ingest load test against a running server (throughput, latency percentiles, first non-200 body). Use a throwaway database and raise `PULSEWARD_ERRORS_RATE_LIMIT`/`PULSEWARD_OBSERVE_RATE_LIMIT`; Observe admits 4 concurrent requests per project, so more workers on one project only measure 429s.
- `docker compose up -d --build --wait` - self-hosted install (`compose.yaml`: Postgres + app on `127.0.0.1:${PULSEWARD_PORT:-8080}`, DB password and `PULSEWARD_SECRET_KEY` generated into volumes on first start by `scripts/docker-entrypoint.sh`, project name `pulseward-host`; `--profile caddy` adds Caddy on 80/443 for `PULSEWARD_BASE_URL` plus on-demand certificates for status page domains; the `PULSEWARD_SMTP_*` variables pass through from a `.env` next to it, empty = set on the admin page).
- `compose.coolify.yaml` - Coolify deployment (published image, `latest` unless `PULSEWARD_VERSION` pins a release line, pulled on every deploy, no build, host port or Caddy; `PULSEWARD_BASE_URL` required, `PULSEWARD_TRUST_PROXY=true`); keep its services in sync with `compose.yaml`.
- `deploy/railway/README.md` - how the Railway template is built (image + `postgres:19`, volume for the generated secret key, variables, limits, test steps); Railway reads nothing from the repo, so update it when `compose.yaml`'s services or required variables change.
- `docker compose -f compose.dev.yaml up -d` - optional dev Postgres on `localhost:5433` if you have none.
- CI and releases (`.github/`, steps in `docs/releasing.md`): `ci.yml` (gofmt, `pnpm run check` against Postgres 19, Docker build plus smoke test `docker run <img> version`, `secrets`: gitleaks over the full history, pinned binary + checksum, config `.gitleaks.toml` allowlisting only the known test fixtures by path and value), `deps`: govulncheck, go-licenses, `pnpm audit --prod --audit-level high`, `release.yml` (a published GitHub release `vX.Y.Z` pushes `pulseward/pulseward` to Docker Hub and `ghcr.io/pulseward/pulseward` (`GITHUB_TOKEN`), linux/amd64 + linux/arm64 cross-compiled without QEMU, OCI labels set in both `release.yml` and the Dockerfile's `LABEL`: change both), then sets the Docker Hub description from `docs/dockerhub.md` with `compose.yaml` inlined at `{{COMPOSE}}` (keep its variables and tags current), `publish-sdk.yml` (tag `sdk-vX.Y.Z` publishes `@pulseward/security` to npm via trusted publishing), Dependabot weekly, minor and patch only (every ecosystem ignores semver-major: majors are bumped by hand). Actions are pinned to commit SHAs.
- Parallel work: agents use sibling git worktrees (`../pulseward-<name>`) with their own database, test database and port. Stop a server by its port (`fuser -k <port>/tcp`), never `pkill pulseward`: other worktrees run the same binary name. Keep scratch files in a directory of your own. When a commit is asked for, make it only after `pnpm run check` exits 0.

# Basic Behaviour

## 1. Think Before Coding

**Don't assume. Don't hide confusion. Surface tradeoffs.**

Before implementing:

- State your assumptions explicitly. If uncertain, ask.
- If multiple interpretations exist, present them - don't pick silently.
- If a simpler approach exists, say so. Push back when warranted.
- If something is unclear, stop. Name what's confusing. Ask.

## 2. Simplicity First

**Minimum code that solves the problem. Nothing speculative.**

- No features beyond what was asked.
- No abstractions for single-use code.
- No "flexibility" or "configurability" that wasn't requested.
- No error handling for impossible scenarios.
- If you write 200 lines and it could be 50, rewrite it.

Ask yourself: "Would a senior engineer say this is overcomplicated?" If yes, simplify.

## 3. Surgical Changes

**Touch only what you must. Clean up only your own mess.**

When editing existing code:

- Don't "improve" adjacent code, comments, or formatting.
- Don't refactor things that aren't broken.
- Match existing style, even if you'd do it differently.
- If you notice unrelated dead code, mention it - don't delete it.

When your changes create orphans:

- Remove imports/variables/functions that YOUR changes made unused.
- Don't remove pre-existing dead code unless asked.

The test: Every changed line should trace directly to the user's request.

## 4. Goal-Driven Execution

**Define success criteria. Loop until verified.**

Transform tasks into verifiable goals:

- "Add validation" → "Write tests for invalid inputs, then make them pass"
- "Fix the bug" → "Write a test that reproduces it, then make it pass"
- "Refactor X" → "Ensure tests pass before and after"

For multi-step tasks, state a brief plan:
```
1. [Step] → verify: [check]
2. [Step] → verify: [check]
3. [Step] → verify: [check]
```

Strong success criteria let you loop independently. Weak criteria ("make it work") require constant clarification.

## 5. Don'ts

- No em dashes (—) in anything you write. Use a hyphen (-), comma, colon, or parentheses instead.
- No filler or pleasantries ("Great question!", "You're absolutely right"). Keep answers short and precise.
- No git commands or commits unless explicitly asked. The user handles git.

# Stack notes

- **Go `ServeMux`**: a method pattern (`GET /`) conflicts with a method-less one (`/api/`) and panics at registration; two modules registering the same pattern panic too. Startup tests build the real mux to catch this.
- **`http.ServeFileFS`** answers paths containing `..` with 400 and drops cache headers on error responses. Intended.
- **Postgres 19** (`compose.yaml`, `compose.dev.yaml`, CI): `uuidv7()` is built in since 18 (use it for primary keys). Docker images (18+) store data in `/var/lib/postgresql/<major>/docker`; mount `/var/lib/postgresql`. A major upgrade needs dump/restore or `pg_upgrade`, so Dependabot skips Postgres majors.
- **Tailwind v4** is CSS-first: no `tailwind.config.js`.
- **React 19**: `ref` is a regular prop, no `forwardRef`. **React Router 8**: import from `react-router` (not `react-router-dom`).
- **rax comes from npm** (`@a31labs/rax`, a caret range in `apps/web/package.json`). Its rules ship inside: `apps/web/node_modules/@a31labs/rax/DESIGN.md`. A fix needed before the next rax release goes into rax first and, until it is published, as a marked override in `src/app.css` ("remove with rax > x.y.z").

When unsure about an API, verify against the installed version rather than assuming.
