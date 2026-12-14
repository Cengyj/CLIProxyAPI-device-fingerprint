#!/usr/bin/env bash
# Rebuild the single-page management UI without changing the upstream checkout.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
revision=34951f816c2f55b736616b24c2e8e5e14c7af3d4
digest=af98c33637659e3524953479e47baaec8a5a34d8203e9d0afebbae6428856c7c
export VERSION=v1.29.6-codex-fp.3
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
archive="${1:-}"
if [[ -z "$archive" ]]; then
  archive="$work/panel.tar.gz"
  curl -qfsSL --retry 3 "https://codeload.github.com/router-for-me/Cli-Proxy-API-Management-Center/tar.gz/$revision" -o "$archive"
fi
printf '%s  %s\n' "$digest" "$archive" | shasum -a 256 -c -
mkdir "$work/source"
tar -xzf "$archive" -C "$work/source" --strip-components=1
cd "$work/source"
cmp LICENSE "$here/dist/LICENSE"
git apply --no-index "$here/management.patch"
cp "$here/codexMode.ts" src/services/api/
cp "$here/codexMode.test.ts" tests/
bun install --frozen-lockfile
bun --bun run verify
for text in "$VERSION" codexDeviceIdentity codex_fingerprint.mode codex-fp-; do
  grep -Fq "$text" dist/index.html
done
# Include the upstream MIT license even when the page is distributed alone.
{
  printf '<!--\n'
  cat LICENSE
  printf '\n-->\n'
  cat dist/index.html
} > "$work/management.html"
mv "$work/management.html" "$here/dist/management.html"
shasum -a 256 "$here/dist/management.html"
