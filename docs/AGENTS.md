# Docs

- User docs are `index.md`, `getting-started/`, `connect/`, `ai/`, `operations/`, `reference/` (each page with frontmatter `title`, `description`, optional `label`, `order`) and `operations.md`, which has no frontmatter: the website's script supplies it.
- The website (`pulseward.dev/docs/`, repo `pulseward-website`) copies them with its `scripts/sync-docs.mjs` and builds `llms-full.txt` from them, so everything there is public. Link between pages with relative `.md` links.
- Any other file without that frontmatter (`dockerhub.md`, this file) stays internal. Do not add frontmatter to one.
- `TestConfigurationDocs` (`internal/config`) fails when a variable of `.env.example` is missing from `operations/configuration.md`.
- Verify the commands in `operations.md` (backup, restore, upgrade) against `compose.yaml` when that changes.
- Public texts on the update check say "no telemetry, only an update check that sends the version".
- `dockerhub.md` becomes the Docker Hub description on release, with `compose.yaml` inlined at `{{COMPOSE}}`: keep its variables and tags current.
- README screenshots live in `images/` as WebP pairs `<name>-light.webp`/`<name>-dark.webp`, shown with `<picture>`.
