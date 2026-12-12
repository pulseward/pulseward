# Contributing to Pulseward

Thanks for your interest. Bug reports, ideas and pull requests are all welcome.

- **Questions and ideas**: [GitHub Discussions](https://github.com/pulseward/pulseward/discussions).
- **Bugs and concrete feature requests**: [issues](https://github.com/pulseward/pulseward/issues), using the templates.
- **Security vulnerabilities**: never in public. Follow [SECURITY.md](SECURITY.md).

For anything larger than a small fix, open an issue first so we can agree on the approach before you spend time on it.

## Development setup

Requirements: Go 1.27, Node 24, pnpm 12 (pnpm only, not npm or yarn) and PostgreSQL 19 (18 or newer works for development; `compose.dev.yaml` starts one in Docker).

```sh
docker compose -f compose.dev.yaml up -d   # optional: Postgres on localhost:5433
cp .env.example .env                       # the defaults match compose.dev.yaml
pnpm install
pnpm run db:migrate                       # creates the database if missing and applies migrations
pnpm run dev:all                          # Go server on :8080 and the Vite dashboard on :5173
```

Open <http://localhost:5173/setup> to create the first administrator. Inside the monorepo the dashboard uses the security SDK as `"@pulseward/security": "workspace:*"`; `pnpm run build` (or `pnpm --filter @pulseward/security build`) builds its `dist/`. Every setting is an environment variable documented in [`.env.example`](.env.example). `pnpm run server:dev` and `pnpm run dev` start the server and the dashboard separately (export `.env` first: `set -a; . ./.env; set +a`).

## Checks

Run these before you open a pull request:

```sh
pnpm run check      # lint (eslint, go vet), typecheck, tests, build
gofmt -l .          # must print nothing
```

Go tests that need PostgreSQL use a test database derived from `DATABASE_URL` (its name plus `_test`, created on first use) and share it, so run them one package at a time: `go test -p 1 ./...`.

Ingest load test (against a running server, throwaway database, rate limits raised): `go run ./apps/server/cmd/loadtest -mode logs|spans|errors|errors-storm -key <ingest key> -workers 1,8,32`.

## How the code is organized

Pulseward is one Go binary on one PostgreSQL database. Each product (Errors, Observe, Security, Uptime) is a self-contained module with its own Go package, database schema, migrations, permissions, routes and UI, and modules talk to each other only through the kernel (`apps/server/kernel`, `apps/web/src/kernel`).

[AGENTS.md](AGENTS.md) is the detailed map: architecture, module contract, access model and conventions. Read the parts that touch your change.

## What a pull request needs

- **Tests** for new behaviour and for bug fixes (a test that fails without the fix). Tenant-scoped endpoints need a test proving another organization's data is not reachable.
- **No new dependencies** (Go modules or npm packages) without discussing them in an issue first.
- **Migrations are add-only**: add a new migration file, never edit one that has shipped.
- **Docs kept current**: update [AGENTS.md](AGENTS.md) when you change architecture, the module contract, conventions, environment variables or commands, `.env.example` for every new variable, and [CHANGELOG.md](CHANGELOG.md) (under `Unreleased`) for user-facing changes.
- **Never log secrets** (API keys, tokens, passwords, raw IPs, emails, payload bodies).
- **UI** uses the `@a31labs/rax` design system and Tailwind for layout; read `apps/web/node_modules/@a31labs/rax/DESIGN.md` before building UI.
- English for code, comments and docs.
- Keep a pull request focused on one change.

## Contributor License Agreement

Contributions are accepted under a Contributor License Agreement (CLA), so the project can offer a commercial license in addition to the AGPL later. You keep the copyright in your contribution; the CLA grants the project a license to use it. Read [CLA.md](CLA.md). On your first pull request the CLA Assistant bot asks you to sign it with one comment; it remembers your signature for later pull requests.

Maintainer setup (once, before the first external pull request): install the [CLA Assistant](https://github.com/apps/cla-assistant) GitHub app for the `pulseward` organization, sign in at <https://cla-assistant.io>, link the `pulseward/pulseward` repository and point it at a Gist with the text of [CLA.md](CLA.md) (the hosted app reads the agreement from a Gist and stores signatures itself, so no workflow and no repository secret are needed). Then mark the CLA check as required in the branch protection of `main`. The self-hosted alternative, the `contributor-assistant/github-action` workflow, needs a token secret to store signatures in a branch or another repository.

## License

By contributing you agree that your contribution is licensed under the project's licenses: [AGPL-3.0-only](LICENSE) for the server and dashboard, [MIT](packages/security-sdk/LICENSE) for the security SDK in `packages/security-sdk`. New source files start with the matching SPDX line (`// SPDX-License-Identifier: AGPL-3.0-only` or `MIT`); `pnpm run lint` checks it.
