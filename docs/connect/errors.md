---
title: Errors with the Sentry SDK
label: Errors (Sentry SDK)
description: Keep the official Sentry SDK of your platform and point its DSN at Pulseward. Upload source maps with sentry-cli or the Sentry bundler plugins.
order: 10
---

Pulseward works with the official Sentry SDKs. Your app keeps its SDK; only the DSN points to Pulseward.

## 1. Create the key

In Pulseward open **Connect > Errors** (or **Project settings > API keys**, product Errors) and create an ingest key. The Connect page shows the DSN:

```
https://<ingest key>@pulseward.example.com/ingest/errors/1
```

A DSN may ship in a browser bundle: it can only send events.

## 2. Configure the SDK

Install the official SDK for each runtime (`@sentry/nextjs`, `@sentry/node`, `@sentry/react`, `sentry-sdk` for Python, `sentry-go`, `sentry/sentry-laravel`, ...) and follow its manual setup. Do not run the Sentry wizard: it creates a project on sentry.io.

```sh
# Pulseward error tracking (Sentry protocol)
SENTRY_DSN=https://<ingest key>@pulseward.example.com/ingest/errors/1
SENTRY_ENVIRONMENT=production
SENTRY_RELEASE=<git sha or version>
```

```js
Sentry.init({
  dsn: process.env.SENTRY_DSN,
  environment: process.env.SENTRY_ENVIRONMENT,
  release: process.env.SENTRY_RELEASE,
});
```

- **environment** is the Pulseward environment slug (`production`, `staging`, ...).
- **release** links issues to releases and to uploaded source maps: use the same value in the SDK and the upload.
- Without a DSN the SDK stays disabled, so local development and tests send nothing.

To check it, trigger `Sentry.captureException(new Error("Pulseward test"))` once. It appears under **Errors > Issues** within seconds.

## What is stored

Pulseward stores error events, user feedback (`feedbackIntegration`, `captureFeedback`, the crash report dialog) and CSP reports, and turns Sentry Crons check-ins into Uptime heartbeat pings. Everything else is accepted and silently dropped, so leave it off:

- Tracing (`tracesSampleRate`), Session Replay and profiling: send traces to [Observe](observe.md) with OpenTelemetry.
- Sentry Logs and metrics: send them to Observe.
- Sentry Crons: check-ins (`Sentry.withMonitor`, `captureCheckIn`) ping the [Uptime heartbeat](uptime.md#heartbeats) monitor of the same project whose name matches the monitor slug ("Nightly backup" matches `nightly-backup`): `in_progress` starts a run, `ok` succeeds, `error` fails. Creating monitors from check-ins is off by default, because the DSN is public and anyone holding it could otherwise create monitors that then alert: create the heartbeat monitors in Uptime yourself, named like the monitor slugs. To let check-ins create them, switch on **Create Uptime monitors from Sentry Crons check-ins** under Errors > Inbound filters (per project); then a check-in with `monitor_config` creates the monitor when none matches, with its crontab or interval, time zone and `checkin_margin` as grace (default 1 minute), within the project's and organization's monitor limits and at most 10 new monitors per project and hour. A check-in without a matching monitor that creates none is dropped. `sentry-cli monitors run` is not supported.

### User feedback

The Sentry feedback widget, `Sentry.captureFeedback` and the crash report dialog (`Sentry.showReportDialog`, served by Pulseward) all land under **Errors > Feedback**, linked to the issue when they name an event. Set `feedbackIntegration({ showBranding: false })`, else the widget shows Sentry's logo; for a form in your own design, call `Sentry.captureFeedback({ message, name, email })` from it.

The DSN is public, so anyone can send feedback. Pulseward drops it when the project's **localhost** or **web crawlers** inbound filter matches, keeps at most 10 reports per client IP and 300 per project and hour (with a Sentry `tunnel`, all reports share your server's IP), and drops the same text sent again within an hour. Feedback never uses up the error event rate limit. The widget's screenshot (`feedbackIntegration({ enableScreenshot: true })`, the default on desktop) is shown in the feedback's details: PNG, JPEG, WebP or GIF up to 2 MB, at most 30 per project and hour (later reports are kept without). Delete spam in the feedback's details (Errors settings permission, audited). To be told about new feedback, create an alert rule with the trigger **A user sends feedback**.

If the app also runs OpenTelemetry, let Sentry run for errors only on top of it (Sentry's guide "Use Sentry for Error Monitoring Only"). Error events then carry the trace ID, and Pulseward links each error to its trace in Observe.

## Source maps and releases

Create a second key of kind **upload** (Project settings > API keys, product Errors). It is a secret: CI only, never in the app or the repository. sentry-cli and the Sentry bundler plugins (`withSentryConfig`, `@sentry/vite-plugin`, `@sentry/webpack-plugin`) read these variables:

```sh
SENTRY_URL=https://pulseward.example.com
SENTRY_AUTH_TOKEN=<upload key>
SENTRY_ORG=<Pulseward organization slug>
SENTRY_PROJECT=<Pulseward project slug>
```

The bundler plugins create and finalize the release themselves. Without a plugin:

```sh
sentry-cli sourcemaps inject ./dist
sentry-cli sourcemaps upload --release "$SENTRY_RELEASE" ./dist
sentry-cli releases new "$SENTRY_RELEASE"
sentry-cli releases set-commits "$SENTRY_RELEASE" --local
sentry-cli releases finalize "$SENTRY_RELEASE"
# after each deploy
sentry-cli releases deploys "$SENTRY_RELEASE" new -e production
```

**Crash-free sessions**: the release list and page show the share of sessions that did not end in a crash or an unhandled error. The Sentry SDKs report sessions on their own once `release` is set: a browser session is a page load, a server session is usually a request. Keep the SDK's session integration on (`browserSessionIntegration` and the Node `httpIntegration` are on by default). Sessions are only counted, never stored one by one, and use no quota.

Use `--local` for commits: Pulseward has no repository integrations. If your build serves its files publicly, delete the maps after the upload.

The issue page names **suspect commits**: the commits of the event's release that changed files of its in-app stack frames (from the changed files `set-commits` sends), else the release's commits. Under **Errors > Repository** (per project) set the repository's https address (GitHub, GitLab, Bitbucket or Gitea/Forgejo layout) and, if the stack paths differ from the repository paths, a code mapping (stack trace root, e.g. `/srv/app/`, and source code root, e.g. `backend/`). In-app frames then link to their file and line at the release's newest commit, else at the default branch.

## Triage

- **External links**: attach tickets (Jira, Linear, GitHub, ...) to an issue on its page; the list marks linked issues, and Copy for AI includes them.
- **Auto-resolve**: **Errors > Issue rules** (per project, off by default) resolves unresolved issues without a new event for a number of days. If the error comes back, the issue is reopened as a regression.
- **Grouping rules**: events form one issue by error type and stack trace, or by the fingerprint the SDK sends. **Errors > Issue rules** (per project) overrides both when the message, error type or transaction matches a pattern: a name of your own puts all matching events into one issue; `{{ default }}` plus `{{ transaction }}`, `{{ type }}` or `{{ message }}` splits an issue by it. The first matching rule wins. Rules apply to new events only; use **Merge** for issues you already have.
- **Saved searches**: "Saved searches" in the issue list's filter bar stores the current search, status, level, environment, sort and project filter for the whole organization. A search is listed only to members who can see all projects it covered.

## Privacy

Fields named like `password`, `secret`, `token`, `auth`, `card` or `ssn`, cookies, authorization headers, bearer tokens and JWTs are always filtered before an event is stored. **Errors > Privacy** (per project) adds your own rules:

- **Fields to filter**: names (`phone`, `address*`, any case) whose value becomes `[Filtered]` in tags, extra data, contexts, breadcrumb data, local variables, request headers, body and query parameters.
- **Masks** for emails, card numbers, IBANs, credentials and IP addresses in messages, exception values, breadcrumbs, URLs, field values and feedback comments. Masking IP addresses also stops storing the client IP; the location derived from it stays.

Both also apply to the event's user, where a match is removed: send a user ID (`Sentry.setUser({ id })`) so that affected users are still counted. The name and email someone enters in the feedback form are kept. The rules apply to events received from then on, do not change stored ones, and do not change which issue an event belongs to.

## Noise and CSP reports

- Filter noise in Pulseward, not in the app: **Errors > Inbound filters** (per project) drops localhost, browser extensions, legacy browsers, crawlers and error message or release patterns. A per-issue hourly cap samples floods.
- CSP violation reports: `report-uri https://pulseward.example.com/ingest/errors/api/1/security/?sentry_key=<ingest key>`.

## Alerts

Alert rules trigger on a new issue, a regression, an escalating issue, a new release, frequency, users affected, volume, spikes and user feedback (in a rule of its own, without filters), with filters for environment, level, release and tags. Before saving, a dry run shows what the rule would have sent over the last 24 hours. See [Alerts and channels](alerts.md).
