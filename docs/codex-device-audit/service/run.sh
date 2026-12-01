#!/bin/sh
# Use an already-installed image only as a network-isolated Linux userspace.
set -eu
src=$(cd "${1:?path to CPA source}" && pwd)
out=${2:?new evidence directory}
mkdir -p "$out"
out=$(cd "$out" && pwd)
test ! -e "$out/wire.jsonl"
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
img=${CPA_AUDIT_IMAGE:-alpine:3.21}
arch=$(docker image inspect --format '{{.Architecture}}' "$img")
tags=codexdeviceaudit
selector='^TestRunningService$'
ws_trial=short
case ${3:-matrix} in
  matrix) set -- ;;
  scope)
    test ! -e "$out/scope.jsonl"
    test ! -e "$out/compatible-scope.jsonl"
    test ! -e "$out/credential-lifecycle.jsonl"
    selector='^TestRunningService(ProviderScope|CredentialLifecycle)$'
    set -- -trimpath -buildvcs=false ;;
  native-scope)
    test ! -e "$out/native-provider-wire.jsonl"
    selector='^TestRunningService(NativeProviderScope|PublicProviderRoutes)$'
    set -- -trimpath -buildvcs=false ;;
  convergence)
    selector='^TestRunningService(Convergence|WebsocketHTTPRecovery)$'
    set -- -trimpath -buildvcs=false ;;
  isolation)
    test ! -e "$out/isolation.jsonl"
    tags="$tags codexdeviceisolation"
    selector='^TestRunningServiceConcurrentAccounts$'
    set -- -trimpath -buildvcs=false ;;
  callers)
    test ! -e "$out/caller-wire.jsonl"
    test ! -e "$out/caller-ownership.jsonl"
    tags="$tags codexdeviceisolation"
    selector='^TestRunningService(ConcurrentCallers|CallerOwnership)$'
    set -- -trimpath -buildvcs=false ;;
  wsload|wstail|wsprofile)
    test ! -e "$out/ws-load.jsonl"
    tags="$tags codexdeviceisolation codexdevicecommercial codexdevicewsload"
    selector='^TestRunningServiceDuplexLoad$'
    ws_trial=$3
    set -- -trimpath -buildvcs=false ;;
  *) echo 'expected matrix, scope, native-scope, convergence, isolation, callers, wsload, wstail or wsprofile' >&2; exit 2 ;;
esac
printf '%s\n' "source=$src" "tags=$tags" "selector=$selector" "GOOS=linux" "GOARCH=$arch" "CGO_ENABLED=0" "GOFLAGS=${GOFLAGS-}" > "$out/run.txt"
printf 'build-arg=%s\n' "$@" >> "$out/run.txt"
(cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build "$@" -mod=readonly -o "$build/server" ./cmd/server)
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c "$@" -mod=readonly -tags "$tags" -o "$build/probe" ./docs/codex-device-audit/service)
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=chatgpt.com' -addext 'subjectAltName=DNS:chatgpt.com,DNS:api.anthropic.com' -keyout "$build/key.pem" -out "$build/cert.pem" >/dev/null 2>&1
(cd "$build" && shasum -a 256 server probe) > "$out/build.sha256"
docker image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$img" >> "$out/build.sha256"
go version >> "$out/build.sha256"
docker run --pull never --rm --cidfile "$out/container.id" --network none --add-host chatgpt.com:127.0.0.1 --add-host api.anthropic.com:127.0.0.1 --cpus=2 --memory=768m \
  -e CPA_AUDIT_WS_MODES -e CPA_AUDIT_WS_HEAP -e CPA_AUDIT_WS_TRIAL="$ws_trial" -v "$build:/audit:ro" -v "$out:/evidence" --tmpfs /tmp -w /tmp --entrypoint /audit/probe \
  "$img" -test.run="$selector" -test.v -test.timeout=180s >"$out/test.log" 2>&1 || { cat "$out/test.log"; exit 1; }
cat "$out/test.log"
