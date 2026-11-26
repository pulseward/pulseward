## What and why

<!-- What does this change, and why? Link the issue: "Closes #123". -->

## How it was tested

<!-- New or changed tests, manual steps. -->

## Checklist

- [ ] `pnpm run check` passes and `gofmt -l .` prints nothing
- [ ] Tests cover the change (tenant-scoped endpoints: another organization's data is not reachable)
- [ ] No new dependencies, or they were agreed in an issue
- [ ] Migrations only added, none edited
- [ ] AGENTS.md, `.env.example` and CHANGELOG.md (`Unreleased`) updated where needed
- [ ] No secrets, emails or raw IPs in logs, fixtures or screenshots
