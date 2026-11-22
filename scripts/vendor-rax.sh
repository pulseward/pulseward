#!/bin/sh
# Packs @a31labs/rax from the last commit of a rax checkout (default ../rax) into vendor/.
# Uncommitted work in the rax checkout is ignored. Run until rax is published to npm.
set -eu
RAX=${1:-../rax}
SHA=$(git -C "$RAX" rev-parse --short HEAD)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
git -C "$RAX" archive HEAD | tar -x -C "$TMP"
(cd "$TMP" && pnpm install --frozen-lockfile >/dev/null && pnpm --filter @a31labs/rax build >/dev/null && cd packages/rax && pnpm pack --pack-destination "$TMP" >/dev/null)
rm -f vendor/a31labs-rax-*.tgz
cp "$TMP"/a31labs-rax-*.tgz "vendor/a31labs-rax-$SHA.tgz"
echo "vendor/a31labs-rax-$SHA.tgz"
