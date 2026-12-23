# Errors module (web)

API, issue states, limits and search are on the server side, which applies here too:

@../../../../server/modules/errors/AGENTS.md

## Issue list and triage

- "Select all N issues that match this query" once every loaded row is selected (`BulkActions` `matching`, `MAX_BULK` in `triage.tsx`), a Trend column (Sparkline) with a 24h/14d toggle (`?trend=14d`), the search help (`search-help.tsx` `SEARCH_SYNTAX`) mirroring `search.go`: change both together.
- The list header shows `total`, a Status column appears with `status=all`; bulk actions toast `updated` and the skipped count.
- `SavedSearches` in the issue list's filter bar (`searches.tsx` `searchQuery` keeps q, status, level, env, sort, order, project).
- Resolve and Ignore menus (`triage.tsx` `StatusMenus`) on the issue page and bulk bar, Activity panel, the event's trace ID linking to `/{org}/observe/traces/{id}` when Observe is visible (else to the issues of the trace).
- The issue page's Merged panel (`merged.tsx`).
- `LinksPanel` (`links.tsx`), a link icon in `IssueTitle`.
- `Issue.sampledEvents` shows on the issue page and in Copy for AI (which also names the status condition).
- `Event.processingNotes` shows above the stack and in Copy for AI. "Filter like this" opens Inbound filters with `?message=` prefilled (unsaved until Save).
- Errors > Repository (`repository.tsx`, `nav[].project`), `frameUrl` in `stacktrace.tsx` ("View in repository" in a frame), `SuspectCommitsPanel` (`suspects.tsx`) on the issue page, both in Copy for AI.
- The release page shows deploys and commits.

## Alert rules

- `alerts.tsx`: a new rule starts from a template (`TEMPLATES`); the drawer shows name, triggers, projects and channels, with filters and advanced options (assign to, cooldowns, mute) in collapsed accordion sections that open on a field error inside them.

## Event view

- `event-viewer.tsx` (switcher: a Popover listing `GET /issues/{issue}/events` with Show more, older (left) / newer (right), counter `eventCount - position + 1` of `eventCount` from the event detail (API `position` 1 = latest, `eventCount` = stored events, env applies), so the latest is "N of N" and the number grows to the right, keys `[`/`]` outside text fields and without modifiers; actions menu: copy event link, copy event ID, Raw JSON = the event API URL in a new tab)
- `client.tsx` `EventFacts` ("This event": 8 rows then Show all; filterable facts and the event's tag chips link to the issue list with `status=all` and a search term, user and IP to the entity pages, the URL scrolls to `#event-request`)
- `stacktrace.tsx` (`useStackView`: App/Full/Raw, App folds runs of library frames into one row with their packages, offered only when a stack mixes app and library frames; frame order kept per viewer in localStorage `pulseward:errors.frameOrder`; stacks over 22 rows show 20 from the crash end plus "Show N more frames"; Copy trace and Raw use `rawExceptions`/`rawThreads`; a chain is an Accordion with the raised exception open and causes collapsed to their top frame)
- `breadcrumbs.tsx` (table oldest first ending in a "This event" row, category `MultiSelect` with more than one category, the last 15 first, data rows expandable as key/value lists)
- `request.tsx` (URL linked only for http/https, Formatted / Raw where Raw is the stored request as an HTTP message, deliberately not curl; collapsible Query/Headers/Body; the server keeps no request cookies or env: `normalize.go` `request()`, Cookie header always `[Filtered]`).
- `EventSections` entries may carry `panel` (a component rendering its own Panel).
