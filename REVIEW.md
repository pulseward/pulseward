# Review instructions

Project rules live in `AGENTS.md` and the nested `AGENTS.md` files it lists. A change that breaks one of them is a finding. This file only says what matters most, at what severity, and what to skip.

## What Important means here

Reserve Important for findings that would break behavior, leak data across tenants, weaken security or lose data:

- A query on tenant data not filtered by the org or project from `kernel.OrgFrom`/`ProjectFrom`/`kernel.ProjectIDs(ctx)`, or filtered by an ID taken from the request body.
- A route that skips `kernel.Router`, names no permission, or uses a weaker route kind than it needs (`Public` where `Org`/`Project` fits, `UserOrToken` on account or token management).
- A permission check outside `Tenancy.Can`/`ProjectsWith`, or one that answers 403 where the rule says 404 (non-members, missing permission).
- A module reading or writing another module's schema or internals, or a cross-schema foreign key other than to `auth.users`, `tenancy.organizations`, `tenancy.projects`, `tenancy.environments`.
- An edited shipped migration, a renamed or removed permission key, or a breaking change to a request or response shape of an `Org`/`Project`/`OrgWide` route (they are the public API).
- An ingest handler that reads or stores before `Deps.Usage.Admit`, acknowledges before the data is committed, or calls `Usage.Record` before the commit.
- An unbounded buffer, queue, map or in-memory window, or a request body read without a size limit.
- Secrets, tokens, passwords, raw IPs, emails or payload bodies in logs or error messages; a secret stored unhashed or unencrypted.
- An outbound request built from user input that bypasses `internal/safehttp`.
- An irreversible security action triggered by a detection alone, or a user state change missing its `Deps.Audit.Record` call.
- A notification delivered by a module itself instead of `Deps.Notify`, or sent before the commit.

Style, naming, refactoring and doc wording are Nit at most.

## Cap the nits

Report at most five Nits per review.

## Do not report

- What CI already enforces: gofmt, eslint, `go vet`, TypeScript errors, SPDX license headers (`scripts/check-licenses.mjs`), dependency licenses, gitleaks, govulncheck, `pnpm audit`.
- Generated or vendored files: `apps/server/internal/webui/dist/`, `dist/`, `pnpm-lock.yaml`, `go.sum`, `packages/security-sdk/dist/`.
- Test fixtures and golden files under `testdata/`, unless the change edits them without the code they mirror.
- Shipped migration comments, and wording in old migrations (they stay as they are).
- Test-only code that intentionally breaks production rules (fake secrets, raw IPs, unscoped queries in setup).
- In `scripts/` and `docs/`: report only if near-certain and severe.

## Always check

- Every new tenant-scoped endpoint has a test proving another tenant's data is not reachable.
- A change to one side of a pair in the "Keep in sync" table of `AGENTS.md` changes the other side too. Flag drift as Important when the pair has no test, Nit otherwise (CI catches those).
- A new environment variable appears in `.env.example` and `docs/operations/configuration.md`.
- A change to a product's ingest, env vars or setup updates its `INTEGRATION_PROMPT.md` (Security: the SDK's) and its Connect page.
- A change to architecture, the module contract, conventions, commands or a non-obvious gotcha updates the matching `AGENTS.md`.
- A user-facing change adds a line under `Unreleased` in `CHANGELOG.md` (Nit).
- No new Go module or npm package without a note in the PR that it was approved.
- No em dashes and no text saying Pulseward rebuilds, clones or replaces another tool (Nit).

## Evidence

- A behavior claim needs a `file:line` citation in the source, not an inference from a name.
- Before flagging a missing check (tenant filter, permission, size limit), confirm it is not already done by `kernel.Router` or a caller; cite where you looked.
