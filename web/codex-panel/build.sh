#!/usr/bin/env bash
# Build the standalone UI from the same management project used by CPA 8.1.22.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
revision=34951f816c2f55b736616b24c2e8e5e14c7af3d4
digest=af98c33637659e3524953479e47baaec8a5a34d8203e9d0afebbae6428856c7c
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
archive="${1:-}"
if [[ -z "$archive" ]]; then
  archive="$work/upstream.tar.gz"
  curl -qfsSL "https://codeload.github.com/router-for-me/Cli-Proxy-API-Management-Center/tar.gz/$revision" -o "$archive"
fi
printf '%s  %s\n' "$digest" "$archive" | shasum -a 256 -c -
mkdir "$work/panel"
tar -xzf "$archive" -C "$work/panel" --strip-components=1
cd "$work/panel"
git apply --no-index "$here/management.patch"
cp "$here/codexMode.ts" src/services/api/
export VERSION=v1.29.6-codex.4
bun install --frozen-lockfile
bun --bun run verify
for key in "$VERSION" codexDeviceIdentity codex_convergence_mode; do
  grep -Fq "$key" dist/index.html
done
# Check the compiled comparison, not just unrelated occurrences of id_token.
bun -e '
  const html = await Bun.file("dist/index.html").text();
  const fields = ["access_token", "id_token", "refresh_token", "account_id", "accountId",
                  "chatgpt_account_id", "chatgpt_user_id", "chatgptUserId"];
  const compact = html.replace(/[`\x22\x27\s]/g, "");
  if (!compact.includes("[" + fields.join(",") + "].every(")) {
    throw new Error("Missing Codex grant comparison in compiled panel");
  }
'
# Preserve the complete upstream MIT notice in the single HTML distribution.
bun -e '
  const license = (await Bun.file("LICENSE").text()).trim();
  const html = await Bun.file("dist/index.html").text();
  await Bun.write("management.html", "<!--\n" + license + "\n-->\n" + html);
'
mkdir -p "$here/dist"
mv management.html "$here/dist/management.html"
shasum -a 256 "$here/dist/management.html"
