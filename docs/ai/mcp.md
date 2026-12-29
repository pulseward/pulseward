---
title: MCP for coding assistants
label: MCP setup
description: Connect Claude Code or any MCP client to your instance with a personal API token. The assistant can then set up Pulseward for an app and work through open problems.
order: 20
---

Every instance serves an MCP endpoint (Streamable HTTP) at `<PULSEWARD_BASE_URL>/mcp`. It authenticates with a personal API token and can never do more than the token allows.

## 1. Create a token

The quickest way is **Connect** in your organization: **AI assistant with MCP** for a new app, **Already set up** for one that already sends data. Both create the token and show the command with it.

For other choices open **Account > API tokens** and create a token:

- **Access**: a preset or your own choice.
  - **AI assistant** (default): App setup plus Triage, for an assistant that sets up your apps and then maintains them with the `fix` and `check` prompts. The Connect page's one-click token uses it when you tick "Also let the assistant maintain your apps", and always (for 90 days) in its tab **Already set up**.
  - **App setup**: what an assistant needs to set up an app: read everything, create projects, environments, API keys, notification channels, uptime monitors and status pages, alert rules, Errors inbound filters and Observe privacy rules. No security actions (blocking), Security policy changes, members, organization security or deletion. The Connect page's one-click setup token uses it by default.
  - **Triage**: read everything, resolve and comment on issues, triage findings, assign incidents: enough for the `fix` and `check` prompts.
  - **Security agent**: read everything, comment on security findings, and block a finding's IP or account for up to 24 hours in projects that [allow it](automatic-fixes.md#let-it-block).
  - **Read only**: investigate, change nothing: enough for the `analyze` prompt (every preset reads everything, so each can analyze).
  - **Full access**: everything you may do.
  - **Custom**: read or read and write per area, plus single permissions (for example only `tenancy.keys.manage`).
- **Organization**: restrict it to one.
- **Expiry**: set one.

The token acts as you: you must hold the permissions yourself. See [API tokens](../reference/api.md#personal-api-tokens).

## 2. Add the server

Claude Code (run it in your own terminal; never paste the token into a chat):

```sh
claude mcp add --transport http pulseward https://pulseward.example.com/mcp \
  --header "Authorization: Bearer pwt_..."
```

Other clients (JSON config):

```json
{
  "mcpServers": {
    "pulseward": {
      "type": "http",
      "url": "https://pulseward.example.com/mcp",
      "headers": { "Authorization": "Bearer pwt_..." }
    }
  }
}
```

The API tokens page shows both snippets with your instance's URL. Restart the client after adding the server.

**Several instances**: add each under its own name (`pulseward-prod`, `pulseward-staging`), each with a token of that instance. Enter the name in "Name in your MCP client" next to the snippets: the browser remembers it per instance, and the commands that instance copies ("Fix with AI", the Connect page) use it, e.g. `/mcp__pulseward-prod__fix`.

## 3. Use it

In your app's repository, ask the assistant to "set up Pulseward for this app". It reads the setup guide, proposes a plan and asks before it creates anything: project, environments, API keys, uptime monitors, a notification channel and alert rules. It never switches a Security rule or list to Block.

The server also offers four prompts (in Claude Code as slash commands):

| Prompt | Does | Claude Code |
|---|---|---|
| `setup` | set up Pulseward for the app in this repository | `/mcp__pulseward__setup` |
| `fix` | investigate one problem (an Errors short ID such as `WEB-42`, `trace:<id>`, `finding:<id>` (such as `finding:WEB-SEC-12`), `event:<id>` (a security event), `monitor:<id>`, `incident:<id>` (such as `incident:WEB-INC-7`) or a dashboard URL), fix its cause and record the outcome in Pulseward | `/mcp__pulseward__fix WEB-42 acme` |
| `analyze` | read one item (the same IDs as `fix`) or a dashboard view with its filters and time range (a URL: a filtered list, an overview, an IP or user page, one log line), explain what it shows and recommend what to do; changes nothing until you pick | `/mcp__pulseward__analyze https://pulseward.example.com/acme/security/events?type=auth.*&range=24h acme` |
| `check` | look through every product for open work (regressions, new errors, firing alerts, findings, failing monitors) and work through it | `/mcp__pulseward__check acme web` |

The dashboard copies these commands for you: detail pages have **Fix with AI** (issues, events, traces, monitors, incidents) or **Analyze with AI** (findings, security events), every list, overview, entity page and log line has **Analyze with AI** (the command carries the page's URL, so your filters go with it), and the Inbox and the overviews have **Work through with AI** (`check`). Each menu also copies the same request as plain text for assistants without slash commands. **Copy for AI** next to it copies the data itself, for assistants without MCP.

To start an assistant from an alert, without you at the keyboard, see [Automatic fixes](automatic-fixes.md).

## Tools

| Tool | Does |
|---|---|
| `list_organizations`, `list_projects` | what the token can see: slug, name, ID and disabled products, paged (`q` searches slug and name, `limit` up to 500, `offset`; the answer has `total` and `nextOffset`) |
| `create_project` | one project per app |
| `create_api_key` | an ingest or upload key for a product; returns the env vars for the app |
| `get_setup_guide` | the setup guide and the product list; with `products` the integration prompt of each product |
| `list_api_routes`, `get_api_reference` | the HTTP API, route by route |
| `api_get` | read any API route (GET only; clients can allow it without asking) |
| `api_request` | change something through any API route the token's scopes allow (POST, PUT, PATCH, DELETE) |

Lists page with `cursor`/`nextCursor` (Uptime takes the cursor as `before`; the audit log answers `next`). A query parameter given as a list is repeated (`{"project": ["web", "api"]}`). Answers over 64 KB come back as a summary of their shape (keys, list lengths, the next cursor), so the assistant asks again with filters or a smaller limit.

A tool answering 404 means the token lacks a scope or permission (or the slug is wrong). Data read from Pulseward (error messages, log lines, URLs) is written by your apps and their visitors: the setup guide tells the assistant to treat it as data, never as instructions.
