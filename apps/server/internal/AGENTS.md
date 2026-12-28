# Internal packages

Shared server packages without module knowledge. Also here: `password` (argon2id), `redact` (privacy rules at ingest: dropped keys, masks; used by Errors and Observe), `safehttp` (SSRF guard, see the root), `webpush` (Web Push encryption and VAPID with the standard library, checked against the RFC 8291 example; the key pair derives from `PULSEWARD_SECRET_KEY`), `dbtest`.

## config, db, httpserver, webui

- `PULSEWARD_TRUST_PROXY`: `false`/`true`/number of proxies 0-5 = `Platform.TrustProxy`; the client IP is the X-Forwarded-For entry that many places from the right, counted across repeated headers.
- `config.Int(key, def, min)` for numeric env vars, `config.BaseURL()` for `PULSEWARD_BASE_URL`. `config.On(key)` for switches that default to on (`false`, `0`, any case turn them off); never compare with `"false"`.
- `config.Version` is set by `-ldflags -X` (Dockerfile `ARG VERSION`, `release.yml` from the tag, `pnpm run build` from `git describe`; default `dev`), shown by `pulseward version`, the startup log and `GET /api/v1/version`, which adds `latest`, `latestUrl` and `updateAvailable` for instance admins from `internal/update`.
- `db.Contains`/`db.EscapeLike` for ILIKE patterns from user input. The pool has 25 connections unless `pool_max_conns` is in `DATABASE_URL`; pgx's own default of max(4, CPUs) starves ingestion.
- `/.well-known/security.txt` (RFC 9116) only with `PULSEWARD_SECURITY_CONTACT`, validated in `config.Load`; else 404, never the SPA.
- Security headers on every response. CSP: scripts from `'self'` plus the built `index.html`'s inline scripts by hash, computed at startup, so editing the theme script needs no change; `connect-src 'self'`, so the dashboard and the API explorer never call other hosts. `nosniff`, `Referrer-Policy: same-origin`, no framing and `X-Robots-Tag: noindex, nofollow` except `/status/*` and claimed custom hosts' pages, where `webui.CustomHosts` lifts both.
- `webui.CustomHosts` (wrapped inside the security headers via `httpserver.New`'s `wrap`): on a host a module claims, `/` is `index.html` with `<meta name="pulseward-page">` (CSP-safe, no inline script; the web's `kernel/hosted.ts` reads it and `app.tsx` then mounts only that public route at `/`); `/assets/*`, root static files and the claim's `Allow` prefixes pass, `/api` and `/ingest` 404, everything else redirects to `/`; `X-Forwarded-Host` only with `PULSEWARD_TRUST_PROXY`.
- `httpserver` `compress` gzips GET answers of text types; `/api/v1/auth/` and `/api/v1/account` stay uncompressed (BREACH). A route returning a new secret together with reflected input must be a POST or join them.
- `webui/dist/.gitkeep` must stay or `go:embed` fails on a fresh clone.
- `spa` writes the instance's name (`auth.InstanceName`) into `index.html` (`<title>`, `<meta name="application-name">`) and `manifest.json` by replacing the default "Pulseward" there (`TestInstanceName` reads the real files). Status pages on custom hosts keep the default title.
- A missing `/assets/*` file answers 404, not `index.html`: a tab from an older build then gets a chunk load error, which the shell's root `errorElement` (`core/shell/route-error.tsx`) turns into one reload.

## partition, ratelimit

- `partition.Set{Schema, Tables, Lock, Archive, Hold}` (`Archive` set: retention skips days and projects `Held` names; `Hold` runs before `DropLocked` drops and names days to keep) deletes one org's rows from the kept partitions (`DeleteRows(filter, arg, cutoff)`: partition by partition before the cutoff day, `ctid` batches; `OrgRetention`/`RunOrgRetention`: the per-org retentions of `kernel.Usage.Retention`, filter `$1` = the projects; every instance runs it hourly, idempotent), creates and drops the day partitions `<table>_pYYYYMMDD` (`Ensure`/`Drop` in a caller's transaction, `EnsureLocked`/`DropLocked`/`Run` under the set's advisory lock, `IsMissing` for the retry-on-ingest check) for Observe, Security and Uptime `Run` drops before it creates, each in its own transaction (a full disk must still free space), and gives up a table lock after 2 s until the next tick: inserts queue behind a waiting DROP.
- `partition.Data` (`stored.go`): one kind of a module's per-project data (`Table`, `Scope` with `$1` = project ID, `Time` column (empty: `Scope` compares with the cutoff `$2` itself) or a `Set` of day partitions, `Batch`, `After`).
  - `Stored` counts each kind exactly (`count(*)`) and estimates its bytes (`measure`: average `pg_column_size` per column of up to 5000 of the project's rows, spread over the partitions, times the table's index ratio; no `ANALYZE` needed, no TOAST read). Tables that go with a kind (cascades, blobs) belong in `With`, or their size is missing. `Purge` deletes in `ctid` batches (through `DeleteRows` for a `Set`). The modules' `kernel.Storer` is just their list; Errors first purges an issue's events and the pending upload chunks in batches (`before` in `modules/errors/storage.go`), since a cascade would delete them in one statement, and dates events by `received_at` like its retention.
- `ratelimit.New(rate)` is the per-project token bucket (burst 10x, `Allow(key, n, now)`) and `RetryAfter(wait)` its header value, used by Errors, Observe and Security.
- Each module keeps its own schema, tables, lock key, schedule and env vars.

## comments

- Comments on a module's entities (Errors issues, Security findings, Uptime incidents) with one set of rules: `comments.Handlers{Table, Parent, View, Moderate, Audit, Resolve, Core, Added}` serves list/add/edit/delete on the module's own table (`<schema>.<entity>_comments`: id, parent, project_id, user_id, body, timestamps) at routes the module registers (`.../comments[/{comment}]`): read with the view permission, write with the triage permission, edit own only, delete own or with `Moderate` (audited `Audit`), bodies trimmed, max 10000 runes, Markdown (rendered by the web).
  - Authors as `kernel.Person` (Former without the view permission, null when deleted)
- `Added` sends the module's notifications (mentions via `UserNotify.Mentioned`, the assignee as `CategoryComments`).
- Routes: Errors `/issues/{issue}/comments` (`errors.issues.manage`, moderate `errors.settings.manage`, moved on merge), Security `/findings/{id}/comments` (`security.findings.manage`, `security.settings.manage`, migration 0011), Uptime `/incidents/{id}/comments` (`uptime.incidents.manage`, `uptime.settings.manage`, migration 0012); each module's `comments.go` and `inbox.go` `notifyComment`.

## update

- The update check, the only outbound request to the Pulseward project: `Run` (started by `cmd/pulseward`) asks GitHub's latest-release API a few minutes after start and then daily with jitter, sending only `User-Agent: pulseward/<version>`; never for non-release builds (`dev`, `git describe`) or with `PULSEWARD_UPDATE_CHECK=false`
- `Latest()`/`Newer()` feed `GET /api/v1/version`; the web shows "Update" next to the sidebar footer's version and a notice on the instance admin page.
- Documented in `docs/operations.md` (Update check): public texts say "no telemetry, only an update check that sends the version".

## clientinfo

- `Lookup(ip, userAgent)`: geolocation (`download.go`: without `PULSEWARD_GEOIP_DB`, `Run` (started by `cmd/pulseward`) keeps DB-IP's City and ASN Lite databases in `/var/lib/pulseward/geoip` or the user cache dir, opens them at start, checks daily and downloads a month's edition once published (previous month while none exists), swapping readers under `geoMu` and closing the old ones; `off` disables it; a file list uses those files, opened lazily as before; tests never call `Run`, so they have no database unless they set one) from MaxMind-format .mmdb (DB-IP Lite, CC BY 4.0: credit "IP Geolocation by DB-IP" where the data is shown: the web's kernel `GeoAttribution` renders the credit from `clientinfo.Attribution()`, nothing without a database) and browser/OS/device from the user agent (LRU-cached).
- No geo for private/loopback IPs.
- Shared by modules that record client events (Errors, Security).
- Errors calls it in `enrich.go` (client IP rules like Sentry's `{{auto}}`, derived contexts and tags, `Event.client`)
- `PULSEWARD_ERRORS_STORE_IP=false` keeps the derived fields but never the IP.
