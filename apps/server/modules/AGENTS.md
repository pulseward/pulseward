# Product modules (server): the module contract

What every product module (`errors`, `observe`, `security`, `uptime`) follows on the server. Each has its own `AGENTS.md` for the details; the web side is in `apps/web/src/modules/AGENTS.md`, the types behind this contract in `apps/server/kernel`.

## Module and schema

- Implement `kernel.Module` (`Info`, `Migrations`, `Permissions`, `Register`), optionally `kernel.Runner` for background work, and add it to `p.Add(...)` in `apps/server/cmd/pulseward` (core first, then products).
- The first migration runs `CREATE SCHEMA <id>`; every table is schema-qualified. Only foreign keys to `auth.users`, `tenancy.organizations`, `tenancy.projects`, `tenancy.environments` may cross schemas.
- **Permissions**: keys `<id>.<area>.<verb>` (`security.findings.view`), declared with scope, label and `MinRole`. Every module declares `<id>.overview.view` (`MinRole: viewer`), the permission to see the product.

## Org-wide views

- A product shows the whole organization; the project is a filter. Data routes use `OrgWide(...)` (`/api/v1/orgs/{org}/<id>/...`, project-scoped permission). The handler filters with `kernel.ProjectIDs(ctx)`, which already holds only the projects the user may see with that permission, narrowed by `?project=<slug>` (repeatable).
- Rows from several projects carry their project slug: map `project_id` with `kernel.ProjectSlugs(ctx)` (built from `kernel.ProjectsFrom`); never read `tenancy` tables.
- Write routes are OrgWide too: the router narrows to projects where the user holds the route's permission, so bulk actions skip the rest.
- `Project(...)` routes (`/api/v1/orgs/{org}/projects/{project}/<id>/...`) stay for per-project configuration (alerts, source maps, settings, keys).
- An entity addressed by URL names its project in its key, like Errors' short IDs `<PROJECT>-<n>` (`/issues/WEB-42`, resolved among `ProjectsFrom`, so hidden projects answer 404; see `modules/errors/scope.go`). Other numbered entities use `kernel.ShortID`/`ResolveShortID` with a tag (`WEB-SEC-12` findings, `WEB-INC-7` incidents): a per-project counter table, the number taken only when a row is really inserted, routes accept the UUID too.
- Dashboard links from the server: `/:org/<id>/...?project=<slug>&env=<env>`; the other URLs are in `apps/web/src/modules/AGENTS.md`.

## Routes

Only through `kernel.Router`. Every `Org`/`Project`/`OrgWide` route names a permission; the router rejects unregistered ones at startup.

| Kind | For |
|---|---|
| `OrgWide`, `Project`, `Org` | product data, per-project configuration, org-level data; accept personal API tokens and are recorded in the route catalog (`Platform.Routes()`, shown to MCP clients) |
| `User` | signed-in, session only: API tokens get 403 `token_not_allowed` |
| `UserOrToken` | signed-in routes a token may call whatever its scopes (e.g. `GET /orgs`); never account or token management |
| `Public`, `PublicOrUser` | no session; `PublicOrUser` (GET) adds the signed-in user, if any, and the handler decides with `Tenancy.Can` |
| `PublicAt` | unauthenticated absolute paths of third-party URL layouts (Uptime Kuma's `/api/push/{token}`); the handler authorizes, e.g. by a token in the path |
| `Ingest`, `IngestWith` | ingestion with an API key (`/ingest/<id>/...`); any origin allowed, no cookies involved |
| `IngestAt` | ingest keys at an absolute path, for clients that cannot add a prefix (gRPC's `/<package>.<Service>/<Method>`); no CORS |
| `Upload`, `UploadAt` | secret `upload` keys: artifacts such as source maps; `UploadAt` for absolute paths of third-party tools (sentry-cli's `/api/0/...`) |

- A project API key is issued for one module and kind and only opens that module's routes of that kind: `ingest` keys may be public (a DSN), `upload` keys are secret. The web's `ModuleDef.ingest` makes the module selectable when creating keys.

## Usage, quotas and stored data

- An ingest handler calls `Deps.Usage.Admit(org, <id>)` before it reads or stores anything (refused: 429 `quota_exceeded`, `Retry-After`, nothing stored) and `Deps.Usage.Record(...)` after the commit for what it accepted.
- Retention per org = min(org value, the module's `retention_days` setting (`kernel.Setting`, changes at runtime)): the housekeeping also applies `Deps.Usage.Retention` (shorter per-org retention) to those projects only.
- Data an organization can archive (core/archive): implement `kernel.Archiver` and ask `Deps.Archive.Held` before retention deletes a day (`partition.Set.Archive` does it for day partitions; see `modules/observe/archive.go`).
- What has to happen before a day partition is dropped goes in `partition.Set.Hold` (Observe rolls its metrics up there).
- A module storing per-project data implements `kernel.Storer` (`storage.go`, a `[]partition.Data` list) so the usage page lists and deletes it: add a kind there with each new data table, or name the table in the `With` of the kind it is deleted with.

## Notifications

- **Alerts**: modules never deliver alerts themselves. An org defines channels once (core/notify); alert rules store channel IDs and call `Deps.Notify.Notify(ctx, org, channelIDs, kernel.Notification{...})` after the commit. It only enqueues; unknown, foreign and disabled channels are skipped. Validate IDs with `ValidChannels` when saving a rule (422 field error).
- Set `Source` (module ID), `Event` (`<entity>.<what>`), `Severity`, a one-line `Title`, a short `Body`, an absolute dashboard `URL` (`PULSEWARD_BASE_URL`), `Fields`, `Project` and `Data` (structured subject, no secrets).
- Name the generic target "Generic webhook" everywhere (type key `webhook`; the old Errors key `generic` exists only in the legacy migration).
- **Personal notifications**: to tell specific users (an assignee, a mentioned member) call `Deps.UserNotify.NotifyUsers(ctx, &org, users, kernel.Category..., n)` after the commit (nil-check `Deps.UserNotify`; set `Source`, `Event`, a one-line `Title`, `URL`, `Project` and a `DedupKey` per subject). core/notifications checks the view permission and skips the actor. Keep the module side in a small `inbox.go` with one-line call sites.

## Audit and other users

- **Audit**: `Deps.Audit.Record` with `Action: "<id>.<entity>.<verb_past>"`. Routine triage (issue status, assignee, own comments) is not audited; irreversible or moderating actions are (deletes, merges, deleting someone else's comment).
- **Other users in module data** (assignees, comment authors): get `kernel.Directory` and `kernel.Tenancy` through a setter wired in `cmd/pulseward` (see `errors.Module.SetCore`). Show users as `kernel.Person` (web: `Person` in `kernel/format.ts`): id, name and avatar only, never the email (viewers cannot list members), and as a former member without name when `Tenancy.Can` says they lost access to the project.
- **Entity pages** (an IP, an end user) belong to the shell; a module only adds sections from its own APIs, see `apps/web/src/modules/AGENTS.md`.
