#!/bin/sh
set -eu
backend=$(cd "${1:?sub2api backend}" && pwd)
wire=$(cd "$(dirname "${2:?CPA wire.jsonl}")" && pwd)/$(basename "$2")
out=${3:?new output directory}
mkdir -p "$out"; out=$(cd "$out" && pwd)
src=$(cd "$(dirname "$0")" && pwd)/forward_test.go.txt
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
python3 - "$backend" "$src" "$tmp/overlay.json" <<'PY'
import json, pathlib, sys
base, src, out = sys.argv[1:]
pathlib.Path(out).write_text(json.dumps({"Replace": {str(pathlib.Path(base, "internal/service/local_cpa_reference_test.go")):src}}))
PY
cd "$backend"
go version > "$out/build.txt"
shasum -a 256 internal/service/openai_{codex_fingerprint,codex_account_identity,gateway_forward,gateway_passthrough,ws_forwarder_v2,ws_http_bridge,ws_pool}.go migrations/225_backfill_codex_fingerprint_seed.sql >> "$out/build.txt"
CPA_WIRE_FIXTURE="$wire" CPA_REF_RESULT="$out/wire.jsonl" go test -mod=readonly -overlay="$tmp/overlay.json" ./internal/service -run '^TestCPADeviceForwardComparison$' -count=1 -v >"$out/test.log" 2>&1 || { tail -35 "$out/test.log";exit 1; }
tail -3 "$out/test.log"
