# Kernel (server)

The contract between modules. A change here touches every module: keep changes additive and small. What modules must do with it is in `apps/server/modules/AGENTS.md`.

- Changing the `Router` changes authentication, CSRF, tenant resolution and the permission check of every route at once.
- `KeyActivity` (optional on the Tenancy, `IngestKeyUsed(projectIDs, module)`: an ingest key of the module was ever used; tenancy writes `api_keys.last_used_at` on every authenticated ingest request, at most once a minute; Errors and Security type-assert it so their overview's `setUp` is also true for a connected app without data yet: the Sentry SDK's sessions, the security SDK's policy fetch)
- `HostClaimer`/`CustomHost` (`host.go`: a module claims custom domains and names the public SPA page rendered at their root; `Platform.ClaimHost` asks every module, served by `webui.CustomHosts`).
- `Usage` (`usage.go`, `Deps.Usage`, core/usage; nil in tests, so product modules set `kernel.NopUsage{}` in `New`): `Admit(org, module)` before ingesting (in-memory; refused = 429 `quota_exceeded` via `kernel.QuotaExceeded` with `Retry-After`), `Record(org, project, module, unit, n)` after the commit (units `UnitEvents`, `UnitLogs`/`UnitTraces`/`UnitMetrics` = Observe bytes, `UnitChecks`), `Limit` for counted resources (uptime monitors), `Retention(module, globalDays)` = `[]Retention{Days, ProjectIDs}` of orgs keeping less than the global retention.
  - Optional `Gauger` on a module (`Gauges(org)`: project -> unit -> current amount, Uptime's monitors) read at display time; optional `Storer` (`Stored(project)` = `[]Stored{Kind, Label, Note, Rows}`, `Purge(project, kind, before)`, unknown kind `ErrNotFound`) for core/usage's project page, implemented by every product module in its `storage.go` as a `[]partition.Data` list.
- `UserNotifier` (`usernotify.go`, `Deps.UserNotify`, core/notifications; may be nil in tests, so callers check it): `NotifyUsers(ctx, org, users, category, n)` puts a personal notification into users' inboxes (categories `CategoryAssigned`/`Comments`/`Mentions`/`Account`), `Mentioned(ctx, org, text)` resolves @handles to member IDs.
- `Mailer` (`Deps.Mail`): `Enabled()` changes at runtime, so check it per request.
- `kernel.BodyTimeout(w, r)` before reading a request body by hand (`DecodeJSON` does it): 30 s, else a stalled client holds the connection.
