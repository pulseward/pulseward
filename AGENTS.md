# Pulseward

Self-hosted developer operations platform: error tracking (Sentry protocol), observability (an OTLP backend and UI, like OpenObserve), application security detection and response, and uptime monitoring in one Go binary on Postgres. First consumers: the team1 member portal and ecosystem hub (Next.js).

## Stack

- **Backend**: Go 1.27, one module (`github.com/a31labs/pulseward`) at the repo root. Stdlib `net/http` `ServeMux` behind `kernel.Router`, no router library. Logging with stdlib `log/slog` (JSON).
- **Database**: PostgreSQL 18 via `pgx/v5` (`pgxpool`). No ORM, no query builder. No Redis, Kafka, ClickHouse or other infrastructure in the core.
- **Jobs**: River (Postgres-backed) when the first job arrives. Uptime checks get their own Go scheduler; ingestion never becomes one job per event.
- **Frontend**: React 19 + TypeScript 6 + Vite 8 + React Router 7 (library mode), SPA embedded into the Go binary. pnpm only, do not use npm or yarn.
- **UI**: `@a31labs/rax` design system (rules: `apps/web/node_modules/@a31labs/rax/DESIGN.md`, read it before building UI) + Tailwind CSS v4 for layout. Icons: `lucide-react` only.
- **Testing**: `go test` (tests needing Postgres read `TEST_DATABASE_URL` and skip when unset), Vitest, Playwright for e2e.

## Design Principles

- **Modules are independent**: several people and agents build modules in parallel. A module is self-contained (Go package, schema, migrations, permissions, routes, UI) and talks to others only through `apps/server/kernel` and `apps/web/src/kernel`. If a change needs another module's internals, the kernel is missing something: raise it, do not reach across.
- **Open protocols in, our UI out**: apps keep the official Sentry SDK (only the DSN points at Pulseward) and the official OpenTelemetry SDKs (OTLP). Never build our own error or telemetry SDK. The only own SDK is the security SDK, which detects and blocks locally in the app and reports to the platform.
- **One binary, one database**: everything runs in one process on one Postgres. Split out only when measured load requires it.
- **Bounded everything**: buffers, queues and in-memory windows have hard caps. Acknowledge ingestion only after the promised persistence.
- **Secure by default**: deny unless allowed, security actions opt-in and audited, a detection alone never justifies an irreversible action.

## Architecture

- `apps/server/kernel` - the contract. `Module` interface, `Router` (mounts routes and enforces authentication, CSRF, tenant resolution and the permission check), `Permission`/`Registry`/`Role`, `Auditor`, `Principal`/`Org`/`Project` context helpers, the JSON error format. Changing it touches every module: keep changes additive and small.
- `apps/server/core/auth` - users, sessions, passwords, OAuth/OIDC, 2FA. Implements `kernel.Authenticator`. Schema `auth`. Instance admin API (`/api/v1/auth/admin/users`: list, disable/enable, reset link; UI `/account/admin`): `startSession` is the one gate refusing disabled users on every sign-in path, `Authenticate` drops their sessions. Sessions store their sign-in method. `GET /api/v1/geoip` (signed in) names the providers of the configured geolocation databases (`{sources: [{name, url}]}`, from the mmdb metadata) and with `?ip=` adds `location` (the IP page's geo/ASN summary).
- `apps/server/core/tenancy` - organizations, projects, environments, memberships, roles, permission grants, invitations, project API keys. Implements `kernel.Tenancy` (incl. `Can`, the single permission check) and `kernel.KeyAuthenticator`. Schema `tenancy`. Project slugs that are dashboard routes under `/:org` (`settings`, the entity pages `ip` and `user`, every product module ID, plus the planned `errors`/`observe`/`security`/`uptime`) are rejected on create and rename; existing colliding projects are logged as a warning at startup (no migration). `GET /orgs/{org}/access` without `?project` adds `projects: {<slug>: project-scoped keys}`; `GET /orgs/{org}/environments` (OrgWide) merges the environments of the projects in scope by slug.
- `apps/server/core/audit` - audit log storage and API. Implements `kernel.Auditor`. Schema `audit`. The org log (`/audit`, filters `action` prefix, `actor`, `target`, `from`/`to`, `id`; `/audit/export?format=csv|json`, audited, max 10000 rows) also shows account events (`auth.*`, no org) of current members since they joined, via `SetMembers(tenancy.MembersSince)` wired in `cmd/pulseward`. Retention: `PULSEWARD_AUDIT_RETENTION_DAYS`.
- `apps/server/core/notify` - org notification channels, their encrypted secrets, the delivery outbox (`notify.deliveries`, worker with `SKIP LOCKED`, backoff 30s/2m/8m/32m, 5 attempts, permanent on 401/403/404/410 and SSRF blocks, 7-day history, response bodies never kept, channel URLs never logged, returned or audited) and all per-type formatting (`format.go`, golden files in `testdata/`). Implements `kernel.Notifier` and `kernel.ChannelImporter`; wired as `Deps.Notify` in `cmd/pulseward` (created right after audit, so every later module gets it). Schema `notify`. API `/api/v1/orgs/{org}/notify/...`: `GET /notify/channels` returns `{channels: [{id, name, type, enabled}]}` for every product's alert rule picker (`notify.channels.view`, MinRole viewer, so project-level alert managers can pick channels; never hosts, URLs or secrets); `GET /notify/channels/details` (host, hasSecret, 7-day delivery counts), channel CRUD, `/channels/{id}/test` and `/deliveries?channel=&status=&source=` need `notify.channels.manage` (admin); create/update/delete/test audited as `notify.channel.*` with name, type and host only. Changing a channel's URL requires re-entering (or clearing) its secret, so a stored secret never follows the channel to a new destination; the audit meta then carries `urlChanged` and `previousHost`. UI: Organization settings > Notifications (`core/settings/notifications.tsx`).
- `apps/server/modules/<id>` - product modules (`errors`, `observe`, `security`, `uptime`).
- `apps/server/modules/errors` alerts (`alert*.go`): org-wide rules with an optional project filter (`project_ids`, empty = all), several triggers (`new_issue`, `regression`, `escalating`, `new_release`, `frequency`, `users` evaluated at ingest in a savepoint with bounded index-backed window counts; `volume`, `spike`, `reminder` every minute in `Run`), AND-combined filters (environment, min level, release or `latest`, tags incl. derived ones, contains, issue type, assigned), channel IDs + optional "assign to", per-issue cooldown (`cooldown_minutes`, default 30, `errors.alert_state`), rule cooldown (`rule_cooldown_minutes`; volume/spike wait at least their window), mute (`muted_until`), dry run over the last 24 h (`POST /alerts/dry-run`, 10 s statement timeout, fixed windows). Notifications are enqueued via `Deps.Notify` after the ingest commit. Users holding `errors.settings.manage` org-wide see every rule; project-level holders only rules listing just their projects. Background work resolves tenants by ID through `SetProjects(tenancy)` (`tenancy.ProjectByID`/`OrgByID`, not part of `kernel.Tenancy`). Migration 0011 converted per-project rules (old `targets` with sealed webhook URLs); at startup `migrateLegacyAlerts` turns each target into an org channel named "<rule> (<host>)" and links it; targets that cannot be decrypted stay and show as `legacyTargets` (columns `project_id`/`targets` are legacy, droppable later). `errors.alert_deliveries` was dropped: deliveries live in `notify.deliveries`.
- `apps/server/modules/observe` - OTLP/HTTP backend (`/ingest/observe/v1/{logs,traces,metrics}`, protobuf and JSON, gzip) and OTLP/gRPC without a gRPC library (`grpc.go`: unary framing and status trailers over the same `export()`), mounted with `IngestAt` at the absolute gRPC paths (`/opentelemetry.proto.collector.<signal>.v1.<Service>/Export`), so an OTLP/gRPC exporter pointed at the server address reaches them directly (the server speaks cleartext HTTP/2; a TLS proxy in front must forward HTTP/2, e.g. h2c, to the backend). Other formats (`ingest_other.go`, through the same `export()` limits): JSON/NDJSON logs (`/v1/json`), Elasticsearch `_bulk`, Loki push (JSON or snappy protobuf), Prometheus remote write (snappy protobuf, decoded with `protowire`; dependency `github.com/golang/snappy`); keys also from Basic auth. Logs, spans and metric points live in day-partitioned tables (`<table>_pYYYYMMDD`, UTC) that `Run` creates ahead and drops after `PULSEWARD_OBSERVE_RETENTION_DAYS`; ingest recreates a missing partition itself. Requests are stored with one COPY and answered after the commit; admission is bounded per project (in-flight cap, memory share, `PULSEWARD_OBSERVE_RATE_LIMIT` items/s) and globally (memory budget, DB writer slots). The environment filter matches the resource attribute `deployment.environment[.name]`. Client fields get `clientinfo` at query time. The dashboard API is org-wide (`OrgWide`, `/api/v1/orgs/{org}/observe/...`, rows carry `project`); a service is a name within a project, the metric catalog is merged by name across projects. Metrics: all five OTLP types (summaries keep count, sum and quantiles), exemplars per point (links to traces); rate/increase/count/percentiles use per-series deltas, converting cumulative points at query time (window `lag` over project, service, environment, attributes; reset = new start time or falling value). Log bodies take any AnyValue; a severity text without a number is mapped to its SeverityNumber. Explore features: saved views (`observe.saved_views`, org-shared URL query strings, `observe.views.manage`), field list/facets (sample of the newest 2000 matching records), live tail (dashboard polling every 2s), service map (spans joined to parent spans of another service). Alerts (`alerts.go`): rules per project on log/span/metric queries (the list page's filters), evaluated every minute by `Run` (claimed with SKIP LOCKED), firing/cooldown/resolved, each sent with `Deps.Notify.Notify` to the rule's `channel_ids` (validated with `ValidChannels`; `Source: "observe"`, events `alert.firing`/`alert.resolved`/`test`, `DedupKey` per rule). Saved views record the projects they covered and are listed only to users who see all of them.
- `apps/server/modules/uptime` - monitors (HTTP(S), TCP, DNS, TLS expiry, heartbeats) on its own scheduler in `Run`: each instance claims due monitors every second with `FOR UPDATE SKIP LOCKED` and a lease (`lease_until`), so checks of one monitor never overlap, also across instances; bounded by 32 worker slots; jitter, retry delay and down backoff in `nextDelay`. Results go to day partitions `check_results_pYYYYMMDD` (retention `PULSEWARD_UPTIME_RETENTION_DAYS`, default 30) plus `daily_stats` rollups (counters per check, percentiles by housekeeping, kept 400 days). State changes open/resolve `incidents` and alert after commit through `Deps.Notify` (one rule per project: channel IDs, degraded, recovery, reminders); maintenance windows suppress alerts. Every outbound check goes through `safehttp` (`New`/`Dialer`); `PULSEWARD_UPTIME_ALLOW_PRIVATE=true` is the instance opt-in for private/loopback targets (link-local stays blocked). Heartbeats: `/api/v1/uptime/heartbeat/{token}[/start|/fail]` (Public route, token is the capability) or `/ingest/uptime/v1/heartbeat/{id}` with an uptime ingest key. Public status pages: SPA `/status/{slug}` (org slug `status` is reserved) reading `GET /api/v1/uptime/public/status-pages/{slug}`, which returns only display names, groups, statuses, daily uptime and posts written for the page. Custom domains: a reverse proxy rewrites `/` to `/status/{slug}` and passes `/assets/*` and `/api/v1/uptime/public/*`.
- `apps/server/modules/security` - security events from the security SDK: `POST /ingest/security/v1/events` (`{events: [...]}`, 1 MB / 500 events, per-event `rejected` list, client-generated event ids make resends idempotent, `PULSEWARD_SECURITY_RATE_LIMIT`) and `GET /ingest/security/v1/policy` (ETag = body hash, `If-None-Match` -> 304). Events live in day partitions (`events_pYYYYMMDD`, `PULSEWARD_SECURITY_RETENTION_DAYS`) with `org_id`, because detection correlates across the projects of an org; the IP is stored as a keyed hash (`ip_hash`) and raw only with `PULSEWARD_SECURITY_STORE_IP=true`, while findings and block actions keep the raw IP of their subject. Detection (`detect.go`) runs after the commit in the ingest request: each platform rule is one SQL aggregate over its window for the event's subject (IP hash or account = email hash, else user ID); one open finding per (org, rule, subject) via a partial unique index; false positives suppress 24 h, resolved 30 min; evidence is snapshotted (`finding_events`, max 200) so it outlives retention. Rules share one config format with the SDK (`model.go` `sdkRules` + `detect.go` `platformRules`; shared names like `brute_force_ip` share defaults). Response = `security.actions` (block/allow/step_up/lock_suggested; active rows are the policy lists), audited, temporary by default; auto block only in enforce mode with `auto_block` on and only for high/critical findings. Alerts are rules with channel IDs -> `Deps.Notify`. Account action values containing `@` are hashed like the SDK does; so are `account` values of the read API (`accountKey`: profile `/accounts/{email}`, `account=` filters), so the dashboard can address an account by email.
- `packages/security-sdk` - `@a31labs/pulseward-security` (TypeScript, ESM, no runtime deps; `/next` adapter as a subpath export; `INTEGRATION_PROMPT.md` is shipped and shown on the Connect page via `?raw` import with `{{ENDPOINT}}` replaced). The SDK reads no proxy header unless `clientIp` is configured (`{trustedProxies: n}` = n-th X-Forwarded-For entry from the right, `{header}`, or a function); local blocks live in per-class tables (account, ip, hammering) that never evict active blocks for window floods; IPv6 is keyed by /64. Its event and policy types mirror `model.go`/`ingest.go`: change both together. `pnpm --filter @a31labs/pulseward-security build` writes `dist/` (ignored).
- `apps/server/cmd/pulseward` - wiring: core first, then product modules, one `p.Add(...)` line each. The server (`newServer`) speaks HTTP/1.1 and cleartext HTTP/2 (`http.Server.Protocols`, h2c with prior knowledge) for gRPC clients.
- `apps/server/internal/{config,db,httpserver,webui}` - env config, pool (25 connections unless `pool_max_conns` is in `DATABASE_URL`; pgx's own default of max(4, CPUs) starves ingestion) + per-module migration runner, health probes and JSON 404s, embedded dashboard (`webui/dist/.gitkeep` must stay or `go:embed` fails on a fresh clone; a missing `/assets/*` file answers 404, not `index.html`: a tab from an older build then gets a chunk load error, which the shell's root `errorElement` (`core/shell/route-error.tsx`) turns into one reload).
- `apps/server/internal/clientinfo` - `Lookup(ip, userAgent)`: geolocation from the optional `PULSEWARD_GEOIP_DB` (MaxMind-format .mmdb, e.g. DB-IP Lite, CC BY 4.0: credit "IP Geolocation by DB-IP" where the data is shown: the web's kernel `GeoAttribution` renders the credit from `clientinfo.Attribution()`, nothing without a database) and browser/OS/device from the user agent (LRU-cached). No geo for private/loopback IPs. Shared by modules that record client events (Errors, Security). Errors calls it in `enrich.go` (client IP rules like Sentry's `{{auto}}`, derived contexts and tags, `Event.client`); `PULSEWARD_ERRORS_STORE_IP=false` keeps the derived fields but never the IP.
- `apps/web/src/kernel` - frontend contract: `api()` client (sends the CSRF header, throws `ApiError` with per-field messages), `ModuleDef` (incl. `entities`, `entityHref`), `useSession()`, `useTenant()` (current org, project filter, environment, `can()`, `canIn(project, permission)` for rows and details of a known project in unfiltered views, and `projects`, the org's projects for selects; semantics in `kernel/context.ts`; `canIn`/`projects` are optional in `TenantContext` so hand-built test contexts stay valid, `useTenant()` fills them), `copy.tsx`, `copy-for-ai.tsx`, `geo.tsx` (`GeoAttribution`, `geoLookup`).
- `apps/web/src/core/shell` - layout, top bar (Org / Product / Project filter / page), product sidebar, environment select, org and project overviews (product panels from `ModuleDef.summary`), entity pages (`entities.tsx`: `/:org/ip/<ip>`, `/:org/user/<id or email>`), redirects of old URLs, router assembly (`src/app.tsx`).
- `apps/web/src/core/auth`, `apps/web/src/core/settings` - auth/account pages and org/project settings, exposed only through their `routes.tsx`.
- `apps/web/src/modules/<id>` - product module UI, one `ModuleDef` in `index.tsx`, listed in `src/modules/index.ts`.

### Module contract

- **Server**: implement `kernel.Module` (`Info`, `Migrations`, `Permissions`, `Register`), optionally `kernel.Runner` for background work.
- **Schema**: the first migration runs `CREATE SCHEMA <id>`; every table is schema-qualified. Never read or write another module's schema. Only foreign keys to `auth.users`, `tenancy.organizations`, `tenancy.projects`, `tenancy.environments` may cross schemas.
- **Product views are org-wide**: a product shows the whole organization; the project is a filter. Data routes use `OrgWide(...)` (`/api/v1/orgs/{org}/<id>/...`, project-scoped permission; the handler filters with `kernel.ProjectIDs(ctx)`, which already holds only the projects the user may see with that permission, narrowed by `?project=<slug>`, repeatable). Rows from several projects carry their project slug (map `project_id` to the slug from `kernel.ProjectsFrom`; never read `tenancy` tables). An entity addressed by URL names its project in its key, like Errors' short IDs `<PROJECT>-<n>` (`/issues/WEB-42`, resolved among `ProjectsFrom`, so hidden projects answer 404; see `modules/errors/scope.go`). Write routes are OrgWide too: the router narrows to projects where the user holds the route's permission, so bulk actions skip the rest. `Project(...)` routes stay for per-project configuration (alerts, source maps, settings, keys).
- **Adopting org-wide views (web)**: set `ModuleDef.orgWide: true` once every page works with `useTenant().project === null` (until then the shell shows "Select a project" for the module's pages); call OrgWide routes with `?project=<slug>` only when `project` is set, plus `env`; links inside the module keep `project` and `env` in the query; mark per-project configuration pages with `nav[].project: true` (the shell asks for a project there; use `projectPath()` for their API). Optionally provide `ModuleDef.summary(org, signal, project?)`: one cheap OrgWide request (with `?project=` when given) returning `{label, value, path, tone?, trend?}[]` figures for the product panel on the org and project overviews, each `path` leading to the list of exactly the counted rows (the shell adds the project filter), `trend` the figure over its period (drawn as a sparkline).
- **Routes**: only through `kernel.Router`: `Project(...)` for project data, `Org(...)` for org-wide, `User(...)` for signed-in, `Public(...)`, `Ingest(...)`/`IngestWith(...)` for API-key ingestion, `IngestAt(...)` for ingest keys at an absolute path (clients that cannot add a prefix, e.g. gRPC's `/<package>.<Service>/<Method>`; no CORS). A project API key is issued for one module and kind and only opens that module's routes of that kind: `ingest` keys (may be public, e.g. a DSN) for `Ingest`/`IngestWith`/`IngestAt`, secret `upload` keys for `Upload` (artifacts such as source maps) and `UploadAt` (absolute paths for third-party tools, e.g. sentry-cli's `/api/0/...`); ingest routes allow any origin (no cookies involved). The web `ModuleDef.ingest` makes the module selectable when creating keys. Every `Org`/`Project` route names a permission; the router rejects unregistered ones at startup.
- **Permissions**: keys `<id>.<area>.<verb>` (`security.findings.view`), declared with scope, label and `MinRole`. Persisted: only ever add, never rename. Every module declares `<id>.overview.view` (`MinRole: viewer`), the permission to see the product.
- **Notifications**: modules never deliver alerts themselves. An org defines notification channels once (core/notify: Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn); alert rules store channel IDs and call `Deps.Notify.Notify(ctx, org, channelIDs, kernel.Notification{...})` after commit (it only enqueues; unknown, foreign and disabled channels are skipped); validate IDs with `ValidChannels` when saving a rule (422 field error) and link to `/:org/settings/notifications?edit=new` when an org has none. Set `Source` (module ID), `Event` (`<entity>.<what>`), `Severity`, a one-line `Title`, a short `Body`, an absolute dashboard `URL` (`PULSEWARD_BASE_URL`), `Fields`, `Project` and `Data` (structured subject, no secrets). Name the generic target "Generic webhook" everywhere (type key `webhook`; the old Errors key `generic` exists only in the legacy migration).
  - Generic webhook body: `{id (delivery ID, stable across retries), event, severity, title, body, url, fields: [{name, value}], project: {slug, name} | null, org: {slug, name}, source, data, timestamp}`, headers `X-Pulseward-Event`, `X-Pulseward-Delivery` and, with a signing secret, `X-Pulseward-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>` (verify in constant time, reject old `t`).
  - Alphorn: Alphorn's native inbound message `{title, message, priority 1-5, tags[]}` plus `source: "pulseward"`, `module`, `event`, `severity`, `url`, `project`, `org`, `fields`, `data` (kept as payload for Alphorn payload filters). Priority: critical 5, error 4, warning 3, info/resolved 2. Tags `pulseward`, `source:<module>`, `event:<event>`, `severity:<s>`, `project:<slug>`. The channel's URL is the Alphorn webhook (`…/n/<publicId>`); its optional API key goes in `Authorization: Bearer`. Alphorn's auto extraction has a `pulseward` source (detects `X-Pulseward-Event`), so Generic webhook bodies sent to Alphorn map the same way; keep `core/notify/testdata/{alphorn,webhook}.json` in sync with its test fixture when the bodies change.
- **Audit**: every state change by a user (config, permissions, keys, security actions) calls `Deps.Audit.Record` with `Action: "<id>.<entity>.<verb_past>"`. Routine triage (issue status, assignee, own comments) is not audited; irreversible or moderating actions are (deletes, merges, deleting someone else's comment).
- **Other users in module data** (assignees, comment authors): a module that needs user names or another user's permission gets `kernel.Directory` and `kernel.Tenancy` through a setter wired in `cmd/pulseward` (see `errors.Module.SetCore`). Show them as id, name and avatar only, never the email (viewers cannot list members), and as a former member without name when `Tenancy.Can` says they lost access to the project.
- **Entity pages**: subjects spanning modules (an IP, an end user of your apps) have a core page (`/:org/ip/<ip>`, `/:org/user/<id or email>`) with a header, copy, Copy for AI and a shell summary (IP: location/ASN via `/api/v1/geoip?ip=`). Each module adds a section from its own APIs through `ModuleDef.entities.{ip,user}` = `{Section, markdown?}` (lazy-load `Section`; `markdown(ctx)` returns a `## <Module>` part for the page's Copy for AI); the shell renders the sections of the modules the user may see, in module order. Release pages stay in Errors (`/:org/errors/releases/<version>`). Link every IP and user shown anywhere with `entityHref(org, kind, value)` (keep the copy button); a value only known as a hash (Security) links to the module's own profile.
- **UI**: `ModuleDef` with `viewPermission`, sidebar `nav`, `routes`, `orgWide`, optional `summary`, `entities` and `publicRoutes` (top-level pages without session or TenantCtx, e.g. `/status/:slug`; their first segment must be a reserved org slug); read tenant data via `useTenant()`, call the API via `api()` with `orgPath()` (OrgWide) or `projectPath()` (Project routes).
- **URLs**: dashboard product views `/:org/<id>/...?project=<slug>&env=<env>` (no `project` = all projects the user may see), entity pages `/:org/ip/<ip>` and `/:org/user/<id or email>`, org overview `/:org`, project overview `/:org/:project`, org settings `/:org/settings`, project settings `/:org/:project/settings`. Old `/:org/:project/<id>/...` links redirect to `/:org/<id>/...?project=:project`; Errors turns an old numeric issue URL into its short ID. API `/api/v1/orgs/{org}/<id>/...` (OrgWide) and `/api/v1/orgs/{org}/projects/{project}/<id>/...` (Project), ingestion `/ingest/<id>/...`. Environments in the filter: the selected project's, or all projects' merged by slug when unfiltered.

### Access model

Every org member holds one predefined role (`viewer` < `member` < `admin` < `owner`); a permission's `MinRole` decides which roles hold it by default, `owner` holds everything. On top, individual permissions can be granted org-wide or for one project. Grants only add, never remove. `Tenancy.Can` is the one check; the client mirrors it in `useTenant().can` for hiding UI only. Non-members and missing permissions both get 404. Org session policies are enforced inside `Can`/`ProjectsWith` for members: `require_two_factor` (403 `two_factor_required`) and `allowed_sign_in` (methods `password` or a provider ID, matched against `Principal.Method` = the session's `auth.sessions.method`; 403 `sign_in_method_required`). An admin can only set a policy their own session meets. `allowed_email_domains` restricts invitations (checked at creation and acceptance).

## Conventions

- **Use rax components** via subpath imports (`@a31labs/rax/button`). Never hand-roll a component rax has. No raw colours or font families: use rax roles (`--rax-*`, Tailwind bridge classes like `bg-surface`, `text-ink-2`).
- **Styling**: Tailwind for layout only. `src/app.css` imports `@a31labs/rax/styles.css` first, then `tailwindcss`, then `@a31labs/rax/tailwind.css`. Do not reorder. No CSS-in-JS, no other component libraries.
- **Dark mode**: rax `data-mode` on `<html>`, toggled by rax `ThemeToggle`.
- **State**: React state and hooks plus router loaders. No Redux, Zustand or React Query unless agreed.
- **Forms**: validation errors from the server (`ApiError.fields`) show next to the field via rax `Field`.
- **Path alias**: `@/*` maps to `apps/web/src/*`.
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
- **Keep AGENTS.md current**: a change to architecture, the module contract, conventions, env vars, commands or a non-obvious gotcha updates this file in the same commit. It is the map for the next session and every agent; stale entries are bugs.
- **Everything is actionable** (UI): values people copy (IDs, short IDs, IPs, trace/span/event IDs, hashes, URLs, release versions, user IDs and emails, key prefixes, DSNs) get a copy button; entities with a view of their own (issue, event, release, environment, user, IP, trace, service, monitor, finding) are links to it (IPs and users to the entity pages, releases to the Errors release page), or to the list filtered by them; counts and statuses ("3 failed", "12 events", "2 regressions") link to the filtered list that shows exactly those rows. Buttons for an action on one row or detail check `canIn(row.project, permission)`, not `can`, so unfiltered views never offer what the server refuses. Use the kernel components for copy (`apps/web/src/kernel/copy.tsx`: `Copyable` for an inline value with its copy button, `useCopy()` for a toast-confirmed copy) instead of hand-rolled ones; entity links are plain react-router `Link`s to the entity's view or filtered list (no wrapper). The shell provides rax `ToastProvider`; tests that render such components wrap them in it.
- **Copy for AI**: every detail view (and list views where useful) offers `CopyForAI` from `apps/web/src/kernel/copy-for-ai.tsx`; the module builds a self-contained Markdown text (what it is, the data, a request for analysis), within the kernel's size cap, with no secrets.

### Commands

- `pnpm run server:dev` - Go server on `:8080` (export `.env` first: `set -a; . ./.env; set +a`).
- `pnpm run db:migrate` - exports `.env`, creates the `DATABASE_URL` database if missing, applies all migrations and exits (`pulseward migrate`; also for deploys before starting). The server itself migrates on start too but fails on a missing database, so a mistyped URL never starts on an empty one.
- `pnpm run dev` - Vite on `PULSEWARD_DEV_PORT` (default `:5173`), proxies `/api`, `/ingest`, `/healthz`, `/readyz` to the port of `PULSEWARD_ADDR` (default `:8080`; `PULSEWARD_API` overrides).
- `pnpm run dev:all` - exports `.env`, then runs the Go server and Vite together (Ctrl-C stops both).
- `pnpm run build` - web build into the embed dir, then `dist/pulseward`.
- `pnpm run check` - lint (eslint + `go vet`), typecheck, tests, build. Run before reporting work as done. Go tests share one test database, so run them with `go test -p 1 ./...` (packages one at a time).
- `gofmt -l .` must print nothing.
- `docker compose up -d` - optional dev Postgres on `localhost:5433` if you have none.
- Parallel work: agents use sibling git worktrees (`../pulseward-<name>`) with their own database, test database and port. Stop a server by its port (`fuser -k <port>/tcp`), never `pkill pulseward`: other worktrees run the same binary name. Keep scratch files in a directory of your own. Commit only after `pnpm run check` exits 0.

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
- **Postgres 18**: `uuidv7()` is built in (use it for primary keys). Docker images store data in `/var/lib/postgresql/18/docker`; mount `/var/lib/postgresql`.
- **Tailwind v4** is CSS-first: no `tailwind.config.js`.
- **React 19**: `ref` is a regular prop, no `forwardRef`. **React Router 7**: import from `react-router` (not `react-router-dom`).
- **rax is packed into `third_party/`** (not `vendor/`: Go treats any `vendor/` dir as module vendoring) as `third_party/a31labs-rax-<sha>.tgz` (packed from the last rax commit). Update with `scripts/pack-rax.sh [path-to-rax]`, then `pnpm add "@a31labs/rax@file:../../third_party/<file>"` in `apps/web`. Switch to the npm version once published. Its rules ship inside: `apps/web/node_modules/@a31labs/rax/DESIGN.md`.

When unsure about an API, verify against the installed version rather than assuming.
