# Releasing

Four automated paths, all in `.github/`:

| What | Trigger | Result |
| --- | --- | --- |
| CI (`ci.yml`) | push to `main`, pull requests | `gofmt`, `pnpm run check` against Postgres 19, Docker build without push and a smoke test (`docker run <image> version`), gitleaks secret scan over the full history (pinned binary + checksum; `.gitleaks.toml` allowlists only the known test fixtures by path and value), and the `deps` job: `govulncheck`, Go module licenses (keep its allowlist in step with `ALLOWED` in `scripts/check-licenses.mjs`), `pnpm audit --prod --audit-level high` |
| Server image (`release.yml`) | a published GitHub release with tag `vX.Y.Z` | Docker Hub `pulseward/pulseward:X.Y.Z`, `:X.Y`, `:latest` and the same tags on `ghcr.io/pulseward/pulseward` (linux/amd64, linux/arm64) |
| Website (`website.yml`) | the same release, no pre-releases | starts the Claude task that syncs pulseward.dev with the release (secret `PULSEWARD_ROUTINE_TOKEN`: the token of the task's API trigger) |
| Security SDK (`publish-sdk.yml`) | a pushed tag `sdk-vX.Y.Z` | npm `@pulseward/security@X.Y.Z` (provenance only once the repository is public) |
| Dependencies (`dependabot.yml`) | weekly | grouped PRs for Go, npm, Actions, Docker images, minor and patch only: majors (Postgres included) are bumped by hand |

GitHub Actions in the workflows are pinned to commit SHAs.

## One-time setup

1. **GitHub repository.** The SDK's `package.json` names `https://github.com/pulseward/pulseward` as its repository, and npm trusted publishing (and provenance) must match the repository that publishes. npm accepts provenance only from public repositories, so `publish-sdk.yml` publishes with `--provenance=false` while the repository is private; switch it back to `--provenance` when it goes public. If the repository lives elsewhere, change `repository.url` in `packages/security-sdk/package.json` first.
2. **Docker Hub** (server image):
   - In Docker Hub, create the repository `pulseward/pulseward` (public).
   - Create an access token. On the free plan that is a personal access token (Account settings > Personal access tokens, scope *Read, Write, Delete*: updating the repository description needs more than *Read & Write*) of a user who may push to the `pulseward` org; it covers all of that user's repositories. With Docker Team or Business, prefer an organization access token limited to `pulseward/pulseward`.
   - In GitHub, Settings > Secrets and variables > Actions:
     - Variables: `DOCKERHUB_USERNAME` = the Docker Hub user the token belongs to (for an organization access token, the org name).
     - Secrets: `DOCKERHUB_TOKEN` = the token.
3. **GitHub Container Registry** (server image): nothing to store; the workflow pushes with its own `GITHUB_TOKEN` (`packages: write`). After the first release, open the package `pulseward` under the `pulseward` org's Packages, set its visibility to *Public* (new GHCR packages start private) and connect it to the repository (Package settings > Manage Actions access: the repository with *Write*), so later releases can push.
4. **npm** (security SDK). The npm organization `pulseward` must exist (npmjs.com > Add organization, free for public packages) with your account as owner. Trusted publishing needs the package to exist, so the first version goes up by hand:
   ```sh
   npm login                         # an account that can publish to the pulseward org (2FA on)
   pnpm install
   cd packages/security-sdk
   pnpm pack --dry-run               # check the file list: dist/, README.md, INTEGRATION_PROMPT.md, LICENSE
   npm publish                       # prepack builds dist/; publishConfig makes it public
   ```
   Then on npmjs.com, package `@pulseward/security` > Settings > Trusted publishing > GitHub Actions:
   - Organization or user: `pulseward`, repository: `pulseward`, workflow file: `publish-sdk.yml`, environment: empty.
   - Tick "Allow npm publish" and save: a new trusted publisher only allows `npm stage publish`, and the workflow's plain `npm publish` then fails with `ENEEDAUTH`.
   - Afterwards, under Publishing access, choose "Require two-factor authentication and disallow tokens", so only the workflow (and you with 2FA) can publish.
   No npm token is stored in GitHub.

## Releasing the server

1. `pnpm run release` (`scripts/release.sh`; releases `origin/main` from a temporary worktree, so uncommitted work in the folder is neither touched nor released; needs `gh` and `claude`, both logged in):
   - Version: minor when `Unreleased` in `CHANGELOG.md` has an `### Added` part, else patch; `pnpm run release 1.0.0` sets it.
   - Writes user-friendly notes from the `Unreleased` entries with Claude (only that text is sent), the full entries folded below them, shows both and asks.
   - Moves the entries under `## [X.Y.Z] - <date>`, commits and pushes, waits for green CI on that commit, publishes the GitHub release `vX.Y.Z`, waits for the image build and checks that Docker Hub has `X.Y.Z` and `latest` for both platforms. It exits 0 only when all of that worked; CI and images take 10 to 20 minutes.
   - `--dry` only prints version and notes, `--yes` does not ask. An agent told to release runs it with `--yes` in the background and reports the notes and the final line.

   CI red: nothing is published. Fix it on `main` and run the command again, it continues with the same version (from the commit that added the heading once newer entries are under `Unreleased`).
2. By hand: move the entries, commit, push, wait for green CI on that commit, then `gh release create vX.Y.Z --target <full sha> --title vX.Y.Z --notes-file <file>`.
3. Nothing to raise for Coolify: `compose.coolify.yaml` uses `latest` by default, so the next redeploy after the image is pushed runs the new release.
4. The `Release image` workflow pushes `pulseward/pulseward:X.Y.Z`, `:X.Y` and `:latest` to Docker Hub and the same tags to `ghcr.io/pulseward/pulseward`, each for linux/amd64 and linux/arm64. A release marked as pre-release (`vX.Y.Z-rc.1`) gets only its own tag.
   Check: `docker buildx imagetools inspect ghcr.io/pulseward/pulseward:X.Y.Z` lists both platforms; `docker inspect` shows the OCI labels (title, description, url, source, documentation, licenses, vendor; set in `release.yml` and the Dockerfile's `LABEL`, keep both in sync).
   The image is built with `VERSION=X.Y.Z` (`pulseward version`, `GET /api/v1/version`).
   Afterwards it replaces the Docker Hub description with `docs/dockerhub.md`, `{{COMPOSE}}` replaced by `compose.yaml` (not for pre-releases). Edit that file for the Docker Hub page; it takes effect with the next release.

The server applies its migrations on start, so updating an installation is pulling the new image and restarting.

## Releasing the security SDK

1. Bump `version` in `packages/security-sdk/package.json` (semver; the SDK is versioned independently of the server), `VERSION` in `packages/security-sdk/src/version.ts` and `sdkLatest` in `apps/server/modules/security/sdk.go` (tests keep all three equal; add an `sdkFeatures` entry per feature that needs the new SDK) and commit it to `main`.
2. Tag and push:
   ```sh
   git tag sdk-vX.Y.Z
   git push origin sdk-vX.Y.Z
   ```
3. `Publish security SDK` checks that the tag matches `package.json`, runs typecheck and tests, and publishes. A mismatch fails before anything is published.

The SDK's event and policy types mirror the server (`model.go`/`ingest.go`): release the server first when a change needs both.

## Deploying with Coolify

Use `compose.coolify.yaml` (keep its services in sync with `compose.yaml`): the published image `pulseward/pulseward:${PULSEWARD_VERSION:-latest}` (pulled on every deploy, so a redeploy picks up every new release), no build, no host port, no Caddy (Traefik owns 80/443), `PULSEWARD_TRUST_PROXY` default `true` (`2` with Cloudflare in front).

1. New Resource > Private Repository (GitHub App) > this repository, branch `main`.
2. Build pack: Docker Compose, Docker Compose location: `/compose.coolify.yaml`.
3. On the `pulseward` service, set the domain `https://<your domain>:8080` (8080 is the container port; Traefik serves 443).
4. Environment Variables: `PULSEWARD_BASE_URL=https://<your domain>` (required: links in alerts, DSNs, push URLs), optionally `PULSEWARD_SMTP_*` and `PULSEWARD_VERSION` (to pin a release line instead of `latest`, e.g. `0.5`).
5. Deploy. The first account created becomes the instance admin.

OTLP/gRPC does not pass Traefik in this setup (HTTP/1.1 to the container); OTLP/HTTP does. Status page custom domains need the Caddy part of `compose.yaml`, or each domain added to the service in Coolify.

Keep the volumes: `app-data` holds the generated `PULSEWARD_SECRET_KEY`; without it stored secrets (2FA, channel URLs, monitor credentials) cannot be decrypted. Postgres major upgrades (19 to 20) need a dump and restore; Dependabot never proposes them.

## arm64

The Dockerfile cross-compiles the Go binary and runs no command in the final stage, so the arm64 image needs no emulation (no QEMU step in `release.yml`). Keep it that way: a `RUN` in the final stage would execute on the target platform and need QEMU.
