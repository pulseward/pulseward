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

Pulseward stores error events, user feedback (`feedbackIntegration`, `captureFeedback`, the crash report dialog) and CSP reports. Everything else is accepted and silently dropped, so leave it off:

- Tracing (`tracesSampleRate`), Session Replay and profiling: send traces to [Observe](observe.md) with OpenTelemetry.
- Sentry Logs and metrics: send them to Observe.
- Sentry Crons: use [Uptime heartbeats](uptime.md#heartbeats).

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

Use `--local` for commits: Pulseward has no repository integrations. If your build serves its files publicly, delete the maps after the upload.

## Noise and CSP reports

- Filter noise in Pulseward, not in the app: **Errors > Inbound filters** (per project) drops localhost, browser extensions, legacy browsers, crawlers and error message or release patterns. A per-issue hourly cap samples floods.
- CSP violation reports: `report-uri https://pulseward.example.com/ingest/errors/api/1/security/?sentry_key=<ingest key>`.

## Alerts

Alert rules trigger on a new issue, a regression, an escalating issue, a new release, frequency, users affected, volume and spikes, with filters for environment, level, release and tags. Before saving, a dry run shows what the rule would have sent over the last 24 hours. See [Alerts and channels](alerts.md).
