---
title: Integration prompts
description: Every product has a prompt for the coding assistant working in your app. It finds what to wire, uses the standard SDKs, and reports what it changed.
order: 10
---

The integration prompts are complete setup guides written for coding assistants (Claude Code, Cursor, Codex and others). They read fine for humans too. Each one works in steps: analyse the app (read only), install and configure, verify with the app's own lint, tests and build, and finish with a report of every change.

## Where to get them

- **Connect page** of each product in your instance: the prompt with your instance's URL filled in. Copy it into your assistant inside the app's repository.
- **Copy AI setup prompt** on the organization and project overview: one guide for all products you can see (analyse once, plan, one product at a time, where the parts meet, a final checklist).
- In the repository:

| Product | Prompt |
|---|---|
| Errors | [`apps/web/src/modules/errors/INTEGRATION_PROMPT.md`](https://github.com/pulseward/pulseward/blob/main/apps/web/src/modules/errors/INTEGRATION_PROMPT.md) |
| Observe | [`apps/web/src/modules/observe/INTEGRATION_PROMPT.md`](https://github.com/pulseward/pulseward/blob/main/apps/web/src/modules/observe/INTEGRATION_PROMPT.md) |
| Security | [`packages/security-sdk/INTEGRATION_PROMPT.md`](https://github.com/pulseward/pulseward/blob/main/packages/security-sdk/INTEGRATION_PROMPT.md) |
| Uptime | [`apps/web/src/modules/uptime/INTEGRATION_PROMPT.md`](https://github.com/pulseward/pulseward/blob/main/apps/web/src/modules/uptime/INTEGRATION_PROMPT.md) |

## What they ask of the assistant

- **Standard SDKs only**: the official Sentry SDK for Errors, the official OpenTelemetry SDKs and the Collector for Observe, no SDK for Uptime. Security is the one product with its own SDK on Node.js, or its HTTP API elsewhere. Never a custom reporter or exporter.
- **Current docs, not memory**: SDK option names change between versions, so the assistant reads the current official docs for the version it installs.
- **No secrets in the repository**: placeholders in `.env.example`, real keys only in untracked env files or the deployment's secret store.
- **The app still runs without Pulseward**: lint, tests and build pass with no Pulseward variable set.

What each prompt does beyond the basics:

- **Errors**: Sentry SDK per runtime, user context, capture where errors are swallowed today, source map upload and releases in CI.
- **Observe**: exporter, instrumentations, logs bridged with trace IDs, and for servers the repository manages, a Collector per host.
- **Security**: finds the sign-in flows, permission checks, admin actions and API routes, wires the SDK in monitor mode and adds tests.
- **Uptime**: a health endpoint, heartbeats for every scheduled job, and a `pulseward-monitors.json` to [import](../connect/uptime.md#import-a-monitor-file).

## With MCP

With the [MCP server](mcp.md) connected, the assistant also does the Pulseward side: it creates the project, keys, monitors and alert rules, asking before each step.
