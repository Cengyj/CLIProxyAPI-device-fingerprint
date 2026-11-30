#!/bin/sh
# Bridge only the isolated container's CPA listener to a local browser.
set -eu
panel=$(cd "$(dirname "${1:?management.html or dist/index.html}")" && pwd)/$(basename "$1")
out=${2:?new evidence directory}
test -f "$panel"
mkdir "$out"
out=$(cd "$out" && pwd)
svc=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$svc/../../.." && pwd)
src=${3:-$root}
tmp=$(mktemp -d)
container=""
relay=""
cleanup() {
  if test -n "$relay"; then kill "$relay" 2>/dev/null || true; wait "$relay" 2>/dev/null || true; fi
  if test -n "$container"; then docker rm -f "$container" >/dev/null 2>&1 || true; fi
  rm -r "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
img=${CPA_AUDIT_IMAGE:-alpine:3.21}
arch=$(docker image inspect --format '{{.Architecture}}' "$img")
(cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -mod=readonly -o "$tmp/server" ./cmd/server)
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -mod=readonly -tags codexdeviceaudit -o "$tmp/probe" ./docs/codex-device-audit/service)
cp "$panel" "$tmp/management.html"
(cd "$tmp" && shasum -a 256 server probe management.html) > "$out/build.sha256"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=chatgpt.com' -addext 'subjectAltName=DNS:chatgpt.com' -keyout "$tmp/key.pem" -out "$tmp/cert.pem" >/dev/null 2>&1
container=$(docker run -d --pull never --network none --add-host chatgpt.com:127.0.0.1 --cpus=2 --memory=768m \
  -v "$tmp:/audit:ro" -v "$out:/evidence" --tmpfs /tmp -w /tmp --entrypoint /audit/probe \
  "$img" -test.run='^TestRunningManagementPanel$' -test.v -test.timeout=22m)
python3 "$svc/panel_relay.py" "$container" "$out/url.txt" &
relay=$!
while test ! -s "$out/url.txt"; do kill -0 "$relay"; sleep 0.1; done
cat "$out/url.txt"
echo "Management key: panel-audit-only"
echo "After initial appears in stages.jsonl, save device in the panel. After enabled appears, save off."
result=$(docker wait "$container")
docker logs "$container" >"$out/test.log" 2>&1
cat "$out/test.log"
exit "$result"
