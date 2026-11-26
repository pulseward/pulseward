# Releasing

Three automated paths, all in `.github/`:

| What | Trigger | Result |
| --- | --- | --- |
| CI (`ci.yml`) | push to `main`, pull requests | `gofmt`, `pnpm run check` against Postgres 19, Docker build without push |
| Server image (`release.yml`) | a published GitHub release with tag `vX.Y.Z` | Docker Hub `pulseward/pulseward:X.Y.Z`, `:X.Y`, `:latest` (linux/amd64) |
| Security SDK (`publish-sdk.yml`) | a pushed tag `sdk-vX.Y.Z` | npm `@pulseward/security@X.Y.Z` with provenance |
| Dependencies (`dependabot.yml`) | weekly | grouped PRs for Go, npm, Actions, Docker images (no Postgres major) |

## One-time setup

1. **GitHub repository.** The SDK's `package.json` names `https://github.com/pulseward/pulseward` as its repository, and npm provenance must match the repository that publishes. If the repository lives elsewhere, change `repository.url` in `packages/security-sdk/package.json` first.
2. **Docker Hub** (server image):
   - In Docker Hub, create the repository `pulseward/pulseward` (public).
   - Create an access token (Account settings > Personal access tokens, or an organization access token) with *Read & Write* on `pulseward/pulseward` only.
   - In GitHub, Settings > Secrets and variables > Actions:
     - Variables: `DOCKERHUB_USERNAME` = the Docker Hub user (or org) the token belongs to.
     - Secrets: `DOCKERHUB_TOKEN` = the token.
3. **npm** (security SDK). Trusted publishing needs the package to exist, so the first version goes up by hand:
   ```sh
   npm login                         # an account that can publish to the pulseward org
   cd packages/security-sdk
   npm publish                       # prepack builds dist/; publishConfig makes it public
   ```
   Then on npmjs.com, package `@pulseward/security` > Settings > Trusted publishing > GitHub Actions:
   - Organization or user: `pulseward`, repository: `pulseward`, workflow file: `publish-sdk.yml`, environment: empty.
   - Afterwards, under Publishing access, choose "Require two-factor authentication and disallow tokens", so only the workflow (and you with 2FA) can publish.
   No npm token is stored in GitHub.

## Releasing the server

1. Make sure `main` is green in CI.
2. GitHub > Releases > Draft a new release, tag `vX.Y.Z` (new tag on `main`), notes, Publish.
   (CLI: `gh release create vX.Y.Z --generate-notes`.)
3. The `Release image` workflow pushes `pulseward/pulseward:X.Y.Z`, `:X.Y` and `:latest`. A release marked as pre-release (`vX.Y.Z-rc.1`) gets only its own tag.

The server applies its migrations on start, so updating an installation is pulling the new image and restarting.

## Releasing the security SDK

1. Bump `version` in `packages/security-sdk/package.json` (semver; the SDK is versioned independently of the server) and commit it to `main`.
2. Tag and push:
   ```sh
   git tag sdk-vX.Y.Z
   git push origin sdk-vX.Y.Z
   ```
3. `Publish security SDK` checks that the tag matches `package.json`, runs typecheck and tests, and publishes. A mismatch fails before anything is published.

The SDK's event and policy types mirror the server (`model.go`/`ingest.go`): release the server first when a change needs both.

## Deploying with Coolify

Either build from the repository (Docker Compose build pack, `compose.yaml`) or use the published image: in `compose.yaml` replace `build: ${PULSEWARD_BUILD_CONTEXT:-.}` with `image: pulseward/pulseward:X.Y` (or `:latest`). Set:

- `PULSEWARD_BASE_URL=https://<your domain>` (links in alerts, DSNs, push URLs)
- `PULSEWARD_TRUST_PROXY=true` (exactly one proxy in front, Coolify's Traefik)
- the domain on the `pulseward` service with port 8080

Keep the volumes: `app-data` holds the generated `PULSEWARD_SECRET_KEY`; without it stored secrets (2FA, channel URLs, monitor credentials) cannot be decrypted. Postgres major upgrades (19 to 20) need a dump and restore; Dependabot never proposes them.

## arm64

The Dockerfile cross-compiles the Go binary and runs no command in the final stage, so arm64 needs no emulation: add `linux/arm64` to `platforms` in `release.yml`.
