---
title: First steps
description: Create an organization and a project, connect your first app from the Connect page, invite your team and add an alert channel.
order: 30
---

## 1. Organization and first project

At `/setup` you create the first account with a password or a [passkey](../operations/configuration.md#passkeys). Then Pulseward asks for an organization and its first project. Create **one project per application**. Each project starts with the environments `production`, `staging` and `development`; the environment your app reports must match one of them (add more under the project's settings). Creating the project opens its Connect page.

## 2. Connect the app

Open **Connect** in the organization (`/<org>/connect?project=<project>`). It offers three ways:

- **AI assistant with MCP** (the default tab): one click creates a setup token (7 days, this organization only, the "App setup" access: projects, keys, channels, monitors and alert rules, but no security actions, members or deletes) and shows the command that connects your coding assistant. Then ask it to set up Pulseward for the app; see [MCP](../ai/mcp.md).
- **Setup prompt**: copy one prompt for a coding assistant without MCP; see [integration prompts](../ai/integration-prompts.md).
- **Manual**: one step per product, each leading to its own Connect page, which creates the key and shows the `.env` block and snippets for several platforms:

| Product | What changes in your app | Guide |
|---|---|---|
| Errors | The Sentry SDK's DSN | [Errors](../connect/errors.md) |
| Observe | The OpenTelemetry exporter endpoint and header | [Observe](../connect/observe.md) |
| Security | Add `@pulseward/security` (Node.js) or send events over HTTP | [Security](../connect/security.md) |
| Uptime | Nothing: monitors check from outside, jobs call a heartbeat URL | [Uptime](../connect/uptime.md) |

A fourth tab, **Already set up**, only connects your AI assistant to an app that already sends data: it creates an "AI assistant" token (90 days, this organization only) and shows the prompt to work through what is open.

You do not need all four products. Start with one; products you do not use can be hidden for an organization or a project.

Each product's Connect page also has its own [integration prompt](../ai/integration-prompts.md) and turns to "set up" by itself once the first data arrives.

## 3. Alerts

Add a [notification channel](../connect/alerts.md) (Slack, Discord, Teams, Google Chat, email, PagerDuty, ntfy, Telegram, push notifications, Alphorn, a signed webhook or a [coding agent](../ai/automatic-fixes.md)) under **Organization settings > Notifications**, then the alert rules. The Connect page's **Finish setup** shows what is still open and offers the recommended alert rules with one click.

## 4. Invite your team

Invite people under **Organization settings > Members**. Roles and per-project grants decide what each person sees. With [email](install.md#email-optional) configured, invitations are sent by mail; otherwise copy the invitation link.

Invited people create their account with a password, a passkey or a sign-in provider. A passkey signs in on its own and counts as two-factor authentication. Under **Account > Security** everyone can add passkeys, which then also serve as the second factor after a password or provider sign-in. The first second factor comes with recovery codes, shown once: keep them.

Every member has one role: viewer, member, admin or owner. Individual permissions can be granted on top, for the whole organization or one project, from the member list; **Organization settings > Roles** shows what each role holds. Under **Organization settings > General > Security**, owners can require two-factor authentication, limit the sign-in methods (a restriction has to include **Passkey** to accept passkey sign-ins) and restrict invitations to email domains.

## 5. Install the dashboard as an app

The dashboard can be installed on phones and computers; it then opens in its own window from the home screen or the app list. It needs HTTPS (or `localhost`).

- **Chrome, Edge and Android**: user menu (top right) > **Install app**. The entry is only there while the browser offers the installation.
- **iPhone and iPad**: Share > **Add to Home Screen** in Safari.
- **Safari on a Mac**: File > **Add to Dock**.

With several instances, give each its own name: **Account > Instance admin > Instance name** (instance admins). It is the name of the installed app and in the browser tab; the default is Pulseward. An app that is already installed takes a new name only after a while, or when you install it again.

The app shows live data and needs a connection: without one it says so. Nothing is stored on the device for offline use.

## 6. Before you rely on it

- [Back up the database and the encryption key](../operations.md#backup).
- Review the [retention settings](../operations.md#retention-and-disk-growth).
- For a public instance: [HTTPS proxy and public URL](public-install.md).
