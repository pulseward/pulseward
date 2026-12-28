# Pulseward

Self-hosted developer operations platform: error tracking (works with the official Sentry SDKs), observability (an OTLP backend and UI), application security detection and response, and uptime monitoring in one Go binary on Postgres. It holds many organizations' telemetry, secrets and client IPs, so a missing tenant filter leaks customer data.

## Stack

- **Backend**: Go 1.27, one module at the repo root. Stdlib `net/http` `ServeMux` behind `kernel.Router`, no router library. Logging with stdlib `log/slog` (JSON).
- **Database**: PostgreSQL 19 via `pgx/v5`. No ORM, no query builder. No Redis, Kafka, ClickHouse or other infrastructure in the core.
- **Background work**: `kernel.Runner` goroutines; Uptime has its own scheduler. There is no job queue; if one is needed, River (Postgres-backed) is the choice. Ingestion never becomes one job per event.
- **Frontend**: React 19, TypeScript 6, Vite 8, React Router 8 (library mode), an SPA embedded into the Go binary. UI: `@a31labs/rax` + Tailwind CSS v4 for layout.

## Commands

Use `pnpm`, not npm or yarn.

- `pnpm run check` - lint (license headers, eslint, `go vet`), typecheck, tests, build. Run it before reporting work as done. `gofmt -l .` must print nothing as well.
- `go test -p 1 ./...` - Go tests share one test database (`DATABASE_URL` with `_test` appended, created on first use), so one package at a time. Without `DATABASE_URL` the Postgres tests skip silently: export `.env` first (`set -a; . ./.env; set +a`). One package: `go test ./apps/server/modules/errors -run TestName`.
- `pnpm --filter web exec vitest run <path>` - one web test file.
- `pnpm run dev:all` - Go server (`PULSEWARD_ADDR`, default `:8080`) and Vite (`PULSEWARD_DEV_PORT`, default `:5173`, proxies the API; `PULSEWARD_API` overrides the target) together, `.env` exported. `dev:restart` kills what listens on those ports first; `server:dev` and `dev` start one side (`server:dev` needs `.env` exported).
- `pnpm run db:migrate` - creates the database if missing and applies all migrations. The server migrates on start too but fails on a missing database, so a mistyped URL never starts on an empty one.
- `docker compose -f compose.dev.yaml up -d` - optional dev Postgres on `localhost:5433`.
- Parallel work: agents use sibling git worktrees (`../pulseward-<name>`) with their own database, test database and port. Stop a server by its port (`fuser -k <port>/tcp`), never `pkill pulseward`: other worktrees run the same binary name. Keep scratch files in a directory of your own. When a commit is asked for, make it only after `pnpm run check` exits 0.

## Design principles

- **Modules are independent**: several people and agents build modules in parallel. A module is self-contained (Go package, schema, migrations, permissions, routes, UI) and talks to others only through `apps/server/kernel` and `apps/web/src/kernel`. It never reads or writes another module's schema. If a change needs another module's internals, the kernel is missing something: raise it, do not reach across.
- **Open protocols in, our UI out**: apps keep the official Sentry SDK (only the DSN points at Pulseward) and the official OpenTelemetry SDKs (OTLP). Never build our own error or telemetry SDK. The only own SDK is the security SDK, which detects and blocks locally in the app and reports to the platform.
- **One binary, one database**: everything runs in one process on one Postgres. Split out only when measured load requires it.
- **Bounded everything**: buffers, queues and in-memory windows have hard caps. Acknowledge ingestion only after the promised persistence.
- **Secure by default**: deny unless allowed, security actions opt-in and audited, a detection alone never justifies an irreversible action.

## Read before you change

Nested `AGENTS.md` files hold the routes, tables, limits and gotchas of their area. Read the one of the area you touch, and the ones above it. A line `@<path>` means: read that file too.

| Area | File |
|---|---|
| Any product module on the server: module contract (routes, permissions, quotas, notifications, audit, org-wide views) | `apps/server/modules/AGENTS.md` |
| One product on the server (`errors`, `observe`, `security`, `uptime`) | `apps/server/modules/<id>/AGENTS.md` |
| The contract between modules (`Module`, `Router`, `Deps`) | `apps/server/kernel/AGENTS.md` |
| Auth, tenancy, audit, mail, notify, notifications, usage, archive, MCP | `apps/server/core/AGENTS.md`, then `apps/server/core/<package>/AGENTS.md` |
| Shared server packages (config, web embedding, partitions, comments, update check, GeoIP) | `apps/server/internal/AGENTS.md` |
| Any dashboard page: UI conventions | `apps/web/src/AGENTS.md` |
| Shared web helpers | `apps/web/src/kernel/AGENTS.md` |
| Layout, navigation, overviews, Connect, Inbox | `apps/web/src/core/shell/AGENTS.md` |
| Product UI: `ModuleDef`, org-wide pages, Connect pages, integration prompts | `apps/web/src/modules/AGENTS.md`, then `apps/web/src/modules/<id>/AGENTS.md` |
| Security SDK `@pulseward/security` (MIT) | `packages/security-sdk/AGENTS.md` |
| User docs, README screenshots | `docs/AGENTS.md` |
| CI, releases (`pnpm run release`), Docker image, Coolify | `RELEASING.md` |
| Railway template | `deploy/railway/README.md` |

## Access and data rules

- **One permission check**: `Tenancy.Can` (roles `viewer` < `member` < `admin` < `owner`, plus additive grants, narrowed by API token scopes and org session policies). The web's `useTenant().can` only hides UI. Non-members and missing permissions both get 404. Details: `apps/server/core/tenancy/AGENTS.md`.
- **Multi-tenancy**: every query on tenant data filters by the org/project from `kernel.OrgFrom`/`ProjectFrom`/`ProjectIDs`, never by IDs from the request body. Each tenant-scoped endpoint gets a test proving another tenant's data is not reachable.
- **Permission keys** are persisted: only ever add, never rename.
- **Schema changes**: new migration files only; never edit a shipped migration, not even its comments.
- **Public API**: every `Org`/`Project`/`OrgWide` route accepts personal API tokens and is listed to MCP clients, so keep request and response shapes stable and 422 field messages helpful.
- **Audit**: every state change by a user (config, permissions, keys, security actions) calls `Deps.Audit.Record`.
- **Secrets at rest**: hash tokens (sessions, API keys, invitations, recovery codes) with SHA-256, passwords with argon2id, encrypt reversible secrets (TOTP, OAuth client secrets) with AES-GCM under `PULSEWARD_SECRET_KEY`.
- **SSRF**: outbound requests built from user input go through `internal/safehttp`, which rejects private, loopback and link-local targets. `safehttp.New(Options)` adds redirects (every hop re-checked), timeouts and the private opt-in; `safehttp.Dialer` guards non-HTTP connections.
- **Logging**: `slog` only. Never log secrets, API keys, session tokens, passwords, TOTP secrets, OAuth codes, raw IPs, emails or payload bodies. Log identifiers.
- **Validation**: at the HTTP boundary (size limit first, then shape, `kernel.DecodeJSON`); trust types inside.

## Conventions

- **Go errors**: return `*kernel.APIError` (`kernel.Errorf`, `kernel.Invalid`) for client errors; wrap others with `fmt.Errorf("context: %w", err)`; the router logs nothing for you, log unexpected errors once.
- **Dependencies**: ask before adding any Go module or npm package.
- **Environment variables**: list each in `.env.example` and `docs/operations/configuration.md`.
- **Docs**: a change to env vars, setup, ingest or a user-visible workflow updates its page in `docs/` in the same commit; user-facing changes also get a line under `Unreleased` in `CHANGELOG.md`.
- **Language**: English only, in UI, docs and code.
- **Wording**: no text in the repo says Pulseward rebuilds, clones or replaces another tool or aims to match its feature set; factual compatibility is fine ("works with the official Sentry SDKs", "imports Uptime Kuma backups").
- **License**: server and dashboard `AGPL-3.0-only`, `packages/security-sdk` MIT. Every Go/TS/JS source file starts with `// SPDX-License-Identifier: AGPL-3.0-only` (`MIT` in the SDK) and a blank line (in Go it would otherwise become the package doc); shipped SQL migrations carry none. The copyright holder is Armin Reiter; the AGPL `LICENSE` text stays unchanged.
- **Plans, specs and design docs** stay local (see `.gitignore`); never commit them.
- **Keep AGENTS.md current**: a change to architecture, the module contract, conventions, commands or a non-obvious gotcha updates the matching `AGENTS.md` in the same commit: this file for rules that matter everywhere, otherwise the file of the folder it is about. State a rule at one level only. Record what an agent would get wrong, not what the code shows. Stale entries are bugs.

## Keep in sync

Pairs no compiler connects. Change both sides in the same commit. "Test" names what fails when they drift; rows without one rely on you. Paths are shortened (`modules/`, `core/` and `kernel/` sit under `apps/server`, web files under `apps/web/src`).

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
| `core/notifications/push.go` `pushMessage` | `apps/web/public/sw.js` `push` handler | - |
| `docs/ai/automatic-fixes.md` "The prompt", "Assess security findings", "Let it block" | web `core/settings/agent-setup.tsx` `agentPrompt` | `notifications.test.tsx` |
| `core/notify/testdata/{alphorn,webhook}.json` | Alphorn's test fixture (other repo) | golden files here only |
| `.env.example` | `docs/operations/configuration.md` | `TestConfigurationDocs` |
| `internal/clientinfo` `Info` | web `kernel/geo.tsx` `GeoLocation`/`ClientInfo` | - |
| `compose.yaml` services and variables | `compose.coolify.yaml`, `deploy/railway/README.md`, `docs/operations.md`, `docs/dockerhub.md` | - |
| OCI labels in `release.yml` | the Dockerfile's `LABEL` | - |
| Commands above | `CONTRIBUTING.md` | - |

## How to work
- **Decide small things yourself.** Pick the sensible option for anything small and reversible, and list those decisions at the end. Ask first about database schema, auth, privacy, money, new dependencies and anything that cannot be undone. Say so when a simpler approach exists.
- **Simplicity.** Minimum code that solves the problem: no features, abstractions, configurability or error handling for cases that weren't asked for or can't happen.
- **Surgical changes.** Every changed line traces to the request. Match the existing style. Remove what your change made unused; list other problems you notice at the end and leave them alone.
- **Verify.** Turn the task into a check (a bug fix starts with a failing test) and loop until it passes. Test what you changed, then run the full check once at the end and report its result.
- No em dashes (U+2014): use a hyphen, comma, colon or parentheses. No filler or pleasantries.
- No git commands or commits unless explicitly asked. The user handles git.
- Commits and PRs carry only the user as author: no `Co-Authored-By`, `Claude-Session` or "Generated with" lines, even where older commits in `git log` have them.

## Stack notes

- **Go `ServeMux`**: a method pattern (`GET /`) conflicts with a method-less one (`/api/`) and panics at registration; two modules registering the same pattern panic too. Startup tests build the real mux to catch this.
- **`http.ServeFileFS`** answers paths containing `..` with 400 and drops cache headers on error responses. Intended.
- **Postgres**: `uuidv7()` is built in since 18 (use it for primary keys). Docker images (18+) store data in `/var/lib/postgresql/<major>/docker`; mount `/var/lib/postgresql`.
- **React 19**: `ref` is a regular prop, no `forwardRef`. **React Router 8**: import from `react-router`, not `react-router-dom`. **Tailwind v4** is CSS-first: no `tailwind.config.js`.
