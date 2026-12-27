# core/audit

Audit log storage and API. Schema `audit`. What modules must record: `apps/server/modules/AGENTS.md`.

- The org log (`/audit`, filters `action` prefix, `actor`, `target`, `from`/`to`, `id`; sorted by `sort=time|action|ip` and `order=desc|asc` with the `before` cursor in that order; `/audit/export?format=csv|json`, audited, max 10000 rows) also shows account events (`auth.*`, no org) of current members since they joined, via `SetMembers(tenancy.MembersSince)` wired in `cmd/pulseward`.
- Retention: the setting `audit.retention_days` (`PULSEWARD_AUDIT_RETENTION_DAYS`), 0 = forever.
