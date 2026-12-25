# Security module (web)

API, rules, policy and response semantics are on the server side, which applies here too:

@../../../../server/modules/security/AGENTS.md

- The findings list's selection bar is `FindingBulkActions`.
- The Policy page confirms before saving a setting newly on block (`blockingEffects`), with the `/overview` `wouldBlock` figures of the last 7 days.
- The Policy page's rule table shows a rule's `needs` as "Needs" with the project's coverage status and its `where` only as "Reacts" (sdk/both = Instantly, platform = After analysis), never as SDK vs platform: every rule is configured on the platform and needs the app's events. Report-only rules offer Off/Monitor only (`ActionControl block={false}`).
- What was done about a finding (`response`): `ResponseBadge`/`responseText` in `lib.tsx`, under the status in the findings list (a column of its own overflows at 1440 px) plus a filter, and the detail's "Response" row, which lists the `details.blockedBy` action with the finding's own. The rule's `policy.action` shows as "Rule action now".
- The actions table shows `refused` under each block's status ("1,235 refused"). Org-wide actions show as "All projects"; the dialog offers that when the permission is held in every project.
- The overview's active blocks link to `/actions?active=true&type=block`, the Actions page's "Active blocks" segment.
- The event list shows a "bot" and an AI agent badge; the "AI agent" row links to the `agent` filter.
- `SdkNotice` (`lib.tsx`) shows outdated SDK versions in the coverage panel and on the overview (info instead of warning once the new version reports and the old one is silent), and the overview's Copy for AI.
