#!/usr/bin/env bash
# Releases the server (RELEASING.md): writes user-friendly notes from CHANGELOG.md with the local `claude` CLI,
# moves the Unreleased entries under the new version, pushes, waits for green CI, publishes the GitHub release
# and waits until its images are on Docker Hub. Exits 0 only when all of that worked.
#   pnpm release              next version (minor with "### Added" entries, else patch)
#   pnpm release 1.0.0        this version
#   pnpm release --dry        only print version and notes
#   pnpm release --yes        do not ask before pushing
# Works on origin/main in a temporary worktree, so uncommitted work here does not matter and stays untouched.
# Needs gh and claude, both logged in. Only the changelog section goes to Claude.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
die() { echo "$*" >&2; exit 1; }

DRY=false YES=false VERSION=
for a in "$@"; do
  case $a in
    --) ;;
    --dry) DRY=true ;;
    --yes) YES=true ;;
    *) [[ $a =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "Usage: pnpm release [X.Y.Z] [--dry] [--yes]"; VERSION=$a ;;
  esac
done

# section <heading>: the entries below "## [<heading>]"
section() { awk -v h="## [$1]" 'index($0, "## [") == 1 {on = index($0, h) == 1; next} on' CHANGELOG.md | sed '/./,$!d'; }

git fetch --quiet --tags origin main
gh auth status >/dev/null 2>&1 || die "gh is not logged in."
[ -z "$(git log --oneline origin/main..main)" ] || die "main has commits that are not pushed: push them first."
REPO=$PWD TMP=$(mktemp -d)
trap 'git -C "$REPO" worktree remove --force "$TMP/main"' EXIT
git worktree add --quiet --detach "$TMP/main" origin/main
cd "$TMP/main"

TOP=$(grep -oPm1 '^## \[\K[0-9]+\.[0-9]+\.[0-9]+' CHANGELOG.md)
CHANGES=$(section Unreleased)
MOVE=true SHA=
if ! git rev-parse -q --verify "refs/tags/v$TOP" >/dev/null; then
  # An earlier run stopped, or the version was prepared by hand. With newer entries above it, main has moved on:
  # release the commit that added the heading.
  [ -z "$CHANGES" ] || SHA=$(git log -1 --format=%H -S"## [$TOP]" -- CHANGELOG.md)
  [ -z "$VERSION" ] || [ "$VERSION" = "$TOP" ] || die "CHANGELOG.md already names the next version $TOP."
  VERSION=$TOP CHANGES=$(section "$TOP") MOVE=false
fi
[ -n "$CHANGES" ] || die "Nothing under Unreleased in CHANGELOG.md."
if [ -z "$VERSION" ]; then
  IFS=. read -r major minor patch <<<"$TOP"
  if grep -q '^### Added' <<<"$CHANGES"; then VERSION=$major.$((minor + 1)).0; else VERSION=$major.$minor.$((patch + 1)); fi
fi
[ "$(printf '%s\n' "$TOP" "$VERSION" | sort -V | tail -1)" = "$VERSION" ] && { ! $MOVE || [ "$VERSION" != "$TOP" ]; } || die "$VERSION is not newer than $TOP."

HEADINGS=("### Highlights" "### Errors" "### Observe" "### Security" "### Uptime" "### Alerts and integrations" "### Dashboard and account" "### Running Pulseward")
PROMPT="You write the release notes of Pulseward, a self-hosted platform for error tracking (Errors), logs, traces and metrics (Observe), application security (Security) and uptime monitoring (Uptime).
Readers use Pulseward or run it on their own server. Stdin is the technical changelog of this release. Use only what it says, never add or guess.

Output only these sections, in this order, leaving out empty ones:
$(printf '%s\n' "${HEADINGS[@]}")
Highlights: only for a release with more than six entries, its one to three most important changes, not repeated below. Alerts and integrations: notification channels, webhooks, push, AI assistants and MCP. Dashboard and account: navigation, phones, organizations, sign-in. Running Pulseward: installing, updating, configuration; start the bullet with \"Action needed:\" if an operator must do something.
Under each: 1-6 bullets, most important first, each on one line: '- **Two to four word topic:** one short sentence saying what the reader can now do or what works better.'
Plain, friendly English for the benefit, not the implementation. Merge entries about the same thing; drop internals nobody would notice. No intro, no outro, no links, no em dashes."

echo "Writing the notes for v$VERSION..." >&2
# Outside the repo, so its AGENTS.md is not loaded; no tools needed.
# valid: only the headings, bullets and blank lines; an error text or a chatty answer is not
valid() {
  grep -q '^- \*\*' <<<"$NOTES" || return 1
  while IFS= read -r line; do
    [[ -z $line || $line == "- **"* ]] || printf '%s\n' "${HEADINGS[@]}" | grep -qxF -- "$line" || return 1
  done <<<"$NOTES"
}
for try in 1 2 3; do
  NOTES=$(cd "$TMP" && claude -p --model sonnet --tools "" -- "$PROMPT" <<<"$CHANGES") || true
  valid && break
  [ $try -lt 3 ] || die "No usable notes from claude, nothing released: $NOTES"
done
NOTES="$NOTES

_Summary written by AI from the changelog below._

<details>
<summary>Full changelog</summary>

$CHANGES

</details>"

printf '\nPulseward v%s\n\n%s\n\n' "$VERSION" "$NOTES"
$DRY && exit 0
$YES || { read -rp "Push to main and publish v$VERSION? [y/N] " ok; [ "$ok" = y ] || die "Nothing released."; }

if $MOVE; then
  sed -i "0,/^## \[Unreleased\]\$/s//&\n\n## [$VERSION] - $(date +%F)/" CHANGELOG.md
  git commit --quiet -m "Release $VERSION" -- CHANGELOG.md
  git push --quiet origin HEAD:main
fi
SHA=${SHA:-$(git rev-parse HEAD)}

echo "Waiting for CI on ${SHA:0:7}..."
for _ in $(seq 120); do
  CI=$(gh run list --workflow ci.yml --commit "$SHA" --limit 1 --json status,conclusion -q '.[0] | .status + "/" + .conclusion')
  [[ $CI == completed/* ]] && break
  sleep 15
done
[ "$CI" = completed/success ] || die "CI is not green ($CI), nothing published. Once it is, run pnpm release again."

gh release create "v$VERSION" --target "$SHA" --title "v$VERSION" --notes-file - <<<"$NOTES"

echo "Waiting for the images..."
for _ in $(seq 120); do
  IMAGE=$(gh run list --workflow release.yml --branch "v$VERSION" --limit 1 --json status,conclusion -q '.[0] | .status + "/" + .conclusion')
  [[ $IMAGE == completed/* ]] && break
  sleep 15
done
[ "$IMAGE" = completed/success ] || die "v$VERSION is published, but its image build is not green ($IMAGE): gh run list --workflow release.yml"
hub() { curl -sSf "https://hub.docker.com/v2/repositories/pulseward/pulseward/tags/$1" | jq -r '.digest + " " + ([.images[].architecture | select(. != "unknown")] | sort | join(","))'; }
IMG=$(hub "$VERSION")
[[ $IMG == *" amd64,arm64" ]] || die "Docker Hub has no complete $VERSION image: $IMG"
[ "$(hub latest)" = "$IMG" ] || die "Docker Hub: latest is not $VERSION."
echo "Released v$VERSION: https://github.com/pulseward/pulseward/releases/tag/v$VERSION, Docker Hub $VERSION and latest (${IMG#* })."
