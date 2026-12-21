# Integrate Pulseward error tracking into this app

You are working inside an application. Connect it to Pulseward error tracking. Pulseward speaks the Sentry protocol: the app uses the **official Sentry SDK** for its platform, only the DSN points to Pulseward. Never write a custom error reporter. Work in the steps below, in order, with small, reviewable changes in the code style of this repository.

What Pulseward needs to know:

- **DSN**: `https://<ingest key>@<pulseward host>/ingest/errors/1`, here `{{ORIGIN}}`. The ingest key is created in Pulseward (project settings → API keys, product Errors). A DSN may ship in a browser bundle: it can only send events.
- **Stored**: error events, user feedback (`feedbackIntegration`, `captureFeedback`, the crash report dialog) and CSP reports; Crons check-ins become Uptime heartbeat pings (below). Everything else is accepted and silently dropped, so do not enable it for Pulseward:
  - tracing (`tracesSampleRate`, `tracesSampler`, `browserTracingIntegration`), Session Replay, profiling: traces belong in Pulseward Observe (OpenTelemetry);
  - Sentry Logs (`enableLogs`, `Sentry.logger`, logging integrations that forward to Sentry Logs) and Sentry metrics: logs and metrics belong in Pulseward Observe (OpenTelemetry);
  - Sentry Crons check-ins (`Sentry.withMonitor`, `captureCheckIn`) are not stored by Errors: each one pings the Pulseward **Uptime** heartbeat monitor of the same project whose name matches the `monitor_slug` ("Nightly backup" matches `nightly-backup`); `in_progress` starts a run, `ok` succeeds, `error` fails. Check-ins never create monitors unless the project switched on "Create Uptime monitors from Sentry Crons check-ins" (Errors > Inbound filters; off by default, since the DSN is public): create one Uptime heartbeat monitor per job yourself, named like its `monitor_slug`, with the job's schedule (with the Pulseward MCP tools, after asking; else name each monitor and its schedule in the report as a step for the user), or tell the user to switch that setting on, after which a check-in with `monitor_config` (schedule crontab or interval, `timezone`, `checkin_margin` as grace) creates its missing monitor. Existing Crons code can stay; for new jobs prefer the heartbeat URL (Uptime prompt). `sentry-cli monitors run` does not work (it needs Sentry's monitor API).
- **Environment**: the SDK's `environment` is the Pulseward environment slug (`production`, `staging`, ...). **Release**: the SDK's `release` links issues to releases and to uploaded source maps; both must use the same value. If the app also sends OpenTelemetry to Pulseward Observe, use the same values there (`deployment.environment.name`, `service.version`). Preview deployments get their own environment (e.g. `preview`), so their releases never reopen an issue resolved in a production release.
- **Source maps and releases**: sentry-cli and the Sentry bundler plugins upload source maps and create releases (with commits and deploys) in Pulseward with a secret **upload** key (project settings → API keys, product Errors, kind upload): `SENTRY_URL={{ORIGIN}}`, `SENTRY_AUTH_TOKEN=<upload key>`, `SENTRY_ORG=<Pulseward org slug>`, `SENTRY_PROJECT=<Pulseward project slug>`. The upload key is a secret: CI only, never in the app or the repo.

**Pulseward MCP**: if your client has the Pulseward MCP tools connected (`list_projects`, `create_api_key`, `api_request`, ...), you can do the Pulseward side yourself instead of sending the user to the dashboard. Find the organization and project with `list_organizations` and `list_projects` (ask if it is unclear which one is this app's), then **ask the user** whether you should create the Errors ingest key for the DSN (`create_api_key`, product `errors`) and, if the build uploads source maps, an upload key (kind `upload`) for CI, and an alert rule (a good start: triggers `new_issue` and `regression`, environment `production`, to a channel from GET `/orgs/{org}/notify/channels`; `get_api_reference` has the body; with the feedback widget also a separate rule with only the trigger `feedback`, no filters), and do each only after they agree. Say what you created (key names and prefixes, never full secrets). If the tools are not connected, offer once to connect them: the user creates a personal API token in {{ORIGIN}}/account/tokens (restricted to this organization, with an expiry, access preset "App setup", or at least the scopes `*.*.view`, `tenancy.keys.manage`, `errors.settings.manage`; they must hold these permissions themselves) and adds the MCP server with the snippet shown there in their own terminal or client config, never by pasting the token into this chat, then restarts the client. If a tool answers 404, the user or the token lacks a permission or scope: say which one instead of working around it. If they decline, they do these steps in Pulseward; tell them where.

## 1. Analyse the project (read only)

Write down (you need it for the report):

1. Languages and frameworks, and every runtime that can throw: browser, server, Edge, serverless functions, workers, queue consumers, cron jobs, CLIs. Package manager, lint/typecheck/test/build commands.
2. An existing Sentry setup (`Sentry.init`, `sentry.*.config.*`, `instrumentation.ts`, `withSentryConfig`). If there is one, only point the DSN at Pulseward (through the env var), review the options below and keep the rest. Note any use of tracing, Sentry Logs or metrics: they do not reach Pulseward, so name their replacement in the report (Observe for traces, logs and metrics) instead of keeping them silently. Sentry Crons check-ins keep working as Uptime heartbeat pings (see above).
3. Other error reporters (Bugsnag, Rollbar, Datadog, a custom `reportError()`): leave them in place and list them in the report.
4. Where errors are handled: global handlers, React error boundaries, `global-error.tsx`/`error.tsx`, framework error hooks, the logger, and `catch` blocks that log and swallow errors.
5. How the app is versioned and deployed: git SHA variables of the platform (`VERCEL_GIT_COMMIT_SHA`, `RAILWAY_GIT_COMMIT_SHA`, `SOURCE_VERSION`, a CI variable), the build pipeline (for source maps), whether built JS is served publicly.
6. An existing OpenTelemetry setup (`@opentelemetry/*`, `@vercel/otel`, `registerOTel`).
7. How the signed-in user is known on server and client (for the user context).

## 2. Install and configure

1. Install the official SDK for each runtime (`@sentry/nextjs`, `@sentry/node`, `@sentry/react`, `@sentry/browser`, `sentry-sdk` for Python, `sentry-go`, `sentry/sentry-laravel` or `sentry/sentry-symfony` for PHP, `io.sentry:sentry-spring-boot-starter-jakarta` for Java, `Sentry.AspNetCore` for .NET, `sentry-ruby`/`sentry-rails`, ...). Do not run the Sentry wizard: it creates a project on sentry.io. Follow the SDK's manual setup instead, from the current docs (docs.sentry.io/platforms/<platform>/, the guide for the framework) for the version you install: option names and file layouts (e.g. Next.js `instrumentation-client.ts`) change between major versions, so do not rely on memory. Without web access, read the installed package's README, types and CHANGELOG. If the docs and this guide disagree on an SDK API, follow the docs; on Pulseward facts (DSN, what is stored or dropped, env vars), follow this guide, and name the difference in the report.
2. Environment variables in `.env.example` with a comment, and in the env validation schema if the app has one. All optional: without a DSN the SDK stays disabled, so local development and tests send nothing.
   ```sh
   # Pulseward error tracking (Sentry protocol). DSN: Pulseward → project settings → API keys (Errors).
   SENTRY_DSN=
   # Browser bundles need a public variable, e.g. NEXT_PUBLIC_SENTRY_DSN / VITE_SENTRY_DSN (same value).
   SENTRY_ENVIRONMENT=production
   SENTRY_RELEASE=
   ```
3. `Sentry.init` in each runtime with `dsn`, `environment`, `release` (from the platform's git SHA unless the app already has a version) and nothing for tracing (`tracesSampleRate` unset). `sendDefaultPii`: keep `false` unless the user agrees; Pulseward derives location and browser from the request either way.
4. **Next.js**: `instrumentation.ts` with `register()` loading the server/Edge config and `export const onRequestError = Sentry.captureRequestError`; `instrumentation-client.ts` (Next 15.3+) or `sentry.client.config.ts`; `app/global-error.tsx` calling `Sentry.captureException`; `withSentryConfig(nextConfig, { org, project, sentryUrl, authToken, silent: !process.env.CI })` reading `SENTRY_ORG`, `SENTRY_PROJECT`, `SENTRY_URL`, `SENTRY_AUTH_TOKEN` from the environment. Do not set `tunnelRoute`: it only forwards to sentry.io.
5. **OpenTelemetry**: the JavaScript SDKs 8+ start their own OpenTelemetry setup. If the app has its own (or Pulseward Observe is being set up), Sentry must not register a second tracer provider: follow the section "Use Sentry for Error Monitoring Only" of Sentry's OpenTelemetry custom setup guide for the installed SDK version (depending on the version `skipOpenTelemetrySetup: true` or `enableOpenTelemetrySetup: false` with `Sentry.openTelemetryIntegration()`). Initialize the app's OpenTelemetry provider before `Sentry.init`, keep its own sampler, propagator and context manager, add no Sentry span processor, sampler or exporter, and leave `tracesSampleRate` unset. Errors then carry the active OpenTelemetry trace ID, and Pulseward links each error event to its trace in Observe.

## 3. Capture what is missed today

- After sign-in, set the user on server and client: `Sentry.setUser({ id })` (an email or username only if the user agrees); clear it on sign-out.
- Error boundaries, framework error hooks and `catch` blocks that log and swallow: add `Sentry.captureException(err)` there. Do not report errors that are rethrown and caught again higher up (no duplicates), expected outcomes (validation errors, 404, auth failures) or every `catch`.
- Background jobs, queue consumers and cron jobs: capture failures, and on short-lived processes `await Sentry.flush(2000)` before exit.
- Add a few useful tags (`Sentry.setTag`): tenant or feature area. Never tokens, passwords, API keys, session IDs or payment data: check `beforeSend` scrubbing if URLs or extras can carry them. Personal data that messages or breadcrumbs may contain (emails, IPs) can also be masked per project under Errors → Privacy.
- Optional, ask first: the feedback widget (`Sentry.feedbackIntegration({ showBranding: false })`: without the option the form shows Sentry's logo; for a form in the app's own design call `Sentry.captureFeedback({ message, name, email })` instead), and CSP violation reports with `report-uri {{ORIGIN}}/ingest/errors/api/1/security/?sentry_key=<ingest key>`.
- Noise is filtered in Pulseward, not in the app: Errors → Inbound filters (per project) drops localhost, browser extensions, legacy browsers, crawlers and error message or release patterns, and a per-issue hourly cap samples floods. Do not build `beforeSend` filters for these; use `beforeSend` only for scrubbing.

## 4. Source maps and releases

For minified browser or bundled server code, upload source maps in the build: `withSentryConfig` (Next.js), `@sentry/vite-plugin`, `@sentry/webpack-plugin`, or `sentry-cli sourcemaps inject` + `sentry-cli sourcemaps upload --release <release>`. Use the same release value as the SDK. If the build serves its files publicly, delete the maps after upload (`sourcemaps.filesToDeleteAfterUpload`). Without `SENTRY_AUTH_TOKEN` the build must still succeed (skip the upload).

Releases: the bundler plugins create and finalize the release themselves. Without a plugin, the CI step runs `sentry-cli releases new <release>`, `sentry-cli releases set-commits <release> --local` (Pulseward has no repository integrations, so not `--auto`) and `sentry-cli releases finalize <release>`; after each deploy `sentry-cli releases deploys <release> new -e <environment>`. Pulseward shows the commits and deploys on the release page, names the commits that changed files of an issue's stack as suspect commits (from the changed files `set-commits` sends), and "Resolve in next release" counts a release from its creation. In Errors → Repository (per project) the user can set the repository address and a code mapping, so in-app stack frames link to their file and line at the release's commit; mention it in the report.

## 5. Verify

- Run the app's lint, typecheck, tests and build; all must pass with no DSN set.
- **Review before reporting** (never skipped): review your whole diff as a separate pass, through a reviewer subagent without your context if your client has one, else yourself as a reviewer would, against this guide, and fix everything it finds before the report, which lists what was found and fixed. Check: only the official Sentry SDK (no custom reporter), tracing, Logs and metrics off for Pulseward (Crons check-ins may stay: they reach Uptime), the same `release` in the SDK and the source map upload, no secrets or real keys in committed files, `.env.example` complete and commented, the app starts and its tests pass without the new env vars, nothing sent that this guide forbids (secrets, bodies, personal data the user did not agree to), every step done or named in the report as skipped with a reason.
- Tell the user how to check it: with the DSN set, trigger `Sentry.captureException(new Error("Pulseward test"))` once (a temporary script or console, not a route left in the code); it appears in Pulseward → Errors → Issues within seconds, with the environment and release.

## 6. Report

Finish with a report. Everything the user still has to do, or has to look up, is in it, nothing only in a file you wrote or an earlier message:

1. Files changed or added, and files written outside the diff by path (an untracked env file with real values), SDK packages and versions installed.
2. Each runtime and how it is initialized.
3. Places where capture was added, and catch blocks deliberately left alone.
4. Env vars added and where to set them (app vs. CI only), and where each value is (the file you wrote it to, the Pulseward page, or the key still to create).
5. Release, deploy and source map setup.
6. Sentry features turned off or left out (tracing, Logs, metrics) and where their data goes instead; Crons monitors kept and the Uptime heartbeat monitor each one maps to (created, or still to create by the user).
7. Open questions and risks (other reporters, OpenTelemetry conflicts, runtimes you could not cover).
8. Last, as the final lines: **Finish in Pulseward**: open {{ORIGIN}}/<org>/connect?project=<slug> → "Finish setup" (what is still open, and the recommended alert rules with one click); or, with the Pulseward MCP tools connected (see above), say "finish the Pulseward setup" and you create the alert rules.
