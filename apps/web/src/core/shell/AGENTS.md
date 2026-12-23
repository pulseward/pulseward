# Shell

Layout, navigation, overviews, Connect, Inbox, entity pages, quick menu, router assembly. Which products are visible: `apps/web/src/modules/AGENTS.md` (Disabled products).

- Layout, top bar (Org / scope: All projects or a project, a soft fill when filtered, the one picker kept on mobile / Product / page), rax `RailShell` (`frame.tsx`; `sidebar.tsx` `railNav`): the rail holds Overview (the filtered project's or the org's), Inbox and, after a `divider`, the visible products, with Connect and Settings at the bottom (`railEnd`), a bottom tab bar on phones (with more than 6 rail items, Connect and Settings move into the user menu there unless current: `phoneRail` in `sidebar.tsx`)
- The subnav column beside it lists the current section's pages with their icons, a row above the page below 1024px.
  - Product: its `nav` in one order for every product: data pages, then the group Configure (entries with `settings: true`), then the `connect` entry last.
  - Overview: "All projects" and the group Projects.
  - Settings (in the rail for everyone): "Organization", the group Projects (project settings, only there, for projects where environments or keys may be managed) and the group Account (`accountNav`).
  - Account pages are mounted at `/:org/settings/account/...` too (`app.tsx`; `AccountLayout` resolves its base path), and `/account/...` redirects there into the last used org (`AccountRedirect` in `pages.tsx`, keeping query and hash), so old links, the user menu and OAuth returns stay in the Settings frame. Outside an org (only without one) the subnav shows the account pages.
- The version line (`about.tsx` `SidebarFooter`: version, website, GitHub, interface settings; logo and name are in the top bar) is the subnav's `footer` from 1024px, else (and on pages without a subnav, e.g. Connect) at the end of the page
- The subnav and the rail collapse to their icons (`subnavCollapsible`, the button before the version, kept per browser in localStorage `pulseward:subnav-collapsed`, the interface settings button as `collapsedFooter`)
- The notification bell in the top bar (`notifications.tsx`, see core/notifications)
- Environment picker in the top bar on product pages (`EnvironmentPicker`, from 768px; below, a select above the page)
- Org and project overviews (product panels from `ModuleDef.summary`)
- The Inbox (`inbox.tsx`, `/:org/inbox?view=mine&project=`): one table of `ModuleDef.inbox(org, signal, {mine, project})` sections of the visible products, newest first, with each product's links to its full filtered lists.
  - Open = Errors regressed or first seen in 24 h (escalating is no stored state), Security open high/critical findings, Uptime open unacknowledged incidents, Observe firing/no-data alert rules. Mine = assigned to the user (Observe returns null).
  - Keep `core/mcp/debug.md`'s "Check for open work" close to it; that file says where it is wider.
  - A section's optional `total`/`more` make the Inbox say "showing N of M" or "the first N".
- Entity pages (`entities.tsx`: `/:org/ip/<ip>`, `/:org/user/<id or email>`)
- The quick menu (`command-palette.tsx`, Ctrl/⌘+K or the top bar's "Jump to": actions, product pages from `visibleModules`/`visibleNav` keeping `project`/`env`, projects, settings by permission, other orgs, account pages, a "Setup & AI" group (Connect pages, copy the setup prompts, MCP, API explorer); a typed IP or user opens its entity page and IDs a product recognises open in it (`ModuleDef.lookup`, pattern only, no requests); add new top-level pages there too)
- **Connect page** (`connect.tsx`, `/:org/connect?project=&way=`, sidebar "Connect" next to Overview): three tabs, one per way; everything else pointing to MCP links to `?way=mcp`.
  - `mcp` (default, "AI assistant with MCP"): `SetupToken` from `core/auth` (exported through its `routes.tsx`, the only import the shell takes from there besides the routes) creates a personal token in one click, restricted to the org, 7 days, behind `useReauth`, and shows the client commands with it, then the short request `mcpSetupPrompt` (`kernel/mcp.ts`, same text as the server's MCP prompt `setup`: change both together).
  - Its scopes are the "App setup" preset `SETUP_SCOPES` from `core/auth/account/scopes.ts`, kept in step with `guide.md` step 3. A Checkbox "Also let the assistant maintain your apps" (default off) adds the manage scopes of `TRIAGE_SCOPES` for the fix and check prompts (`MAINTAIN_SCOPES` = both lists deduped, the preset "AI assistant", the token dialog's default). The token dialog offers AI assistant, App setup, Triage (`TRIAGE_SCOPES`), Read only, Full access and Custom with single permissions.
  - `prompt` copies the full setup prompt; `manual` is one step per visible product linking to its Connect page, marked done once the checklist below sees its data.
- **Finish setup** (`finish-setup.tsx`): per project a checklist of a notification channel, data per product (`summary().setUp`) and an alert rule per product the user may configure (`ModuleDef.alerts.has`), and "Create the recommended alerts" (`alerts.create`) for the open ones.
  - Unfiltered: `FinishSetupProjects`, every project with its open step count linking to its checklist; `useFinishSetup().settled` = the count is final, also when channels cannot load. `FinishSetupBanner` on the project overview counts the open steps.
  - The setup prompts end with a "Finish in Pulseward" block pointing here or to MCP, and `core/mcp/guide.md` names the same recommended rules.
- **API keys for all products** (`connect-keys.tsx` `AllKeys`): creates one ingest key per product with `ModuleDef.ingest.env` (plus `ingest.upload.env` keys for CI) in one step and shows the `.env` once, keys staying separate per product.
- Redirects of old URLs and the router assembly are in `src/app.tsx`.
