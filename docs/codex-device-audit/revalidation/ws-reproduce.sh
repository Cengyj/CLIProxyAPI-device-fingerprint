#!/bin/sh
# Run the same receiver/benchmark probes against the frozen starting tree and CPA.
set -eu
base=$(cd "${1:?frozen baseline source directory}" && pwd)
out=${2:?new evidence directory}
mkdir "$out"
out=$(cd "$out" && pwd)
src=$(cd "$(dirname "$0")/../../.." && pwd)
mkdir "$out/probes"
for name in codex_websockets_execution_isolation_test.go codex_websockets_convergence_test.go codex_websockets_http_continuation_test.go codex_device_fingerprint_websocket_bench_test.go; do
  cp "$src/internal/runtime/executor/$name" "$out/probes/$name"
done
python3 - "$base" "$src" "$out" <<'PY'
import json,pathlib,sys
base,src,out=map(pathlib.Path,sys.argv[1:])
for name,tree in [('baseline',base),('candidate',src)]:
    replacements={str(tree/'internal/runtime/executor'/p.name):str(p) for p in (out/'probes').iterdir()}
    (out/(name+'-overlay.json')).write_text(json.dumps({'Replace':replacements}))
PY
for variant in baseline candidate; do
  tree="$src"
  if [ "$variant" = baseline ]; then tree="$base"; fi
  (cd "$tree" && GOPROXY=off GOMAXPROCS=2 go test -c -p 1 -mod=readonly -vet=off -trimpath -buildvcs=false -overlay "$out/$variant-overlay.json" -o "$out/$variant.test" ./internal/runtime/executor)
  shasum -a 256 "$out/$variant.test" >> "$out/binaries.sha256"
  "$out/$variant.test" -test.run='^(TestCodexWebsocketConvergenceReceiver|TestCodexConvergedWebsocket(ControlOwner|PreviousOwnership|ConcurrentExecutions)|TestCodexPublicWebsocketHTTPContinuation|TestCodexWebsocketHTTPUpgradeRetryIdentity|TestCodexWebsocketConvergedHandshakeBeforeFrame)$' -test.v -test.count=1 -test.timeout=60s > "$out/$variant-receivers.log" 2>&1
  (cd "$tree" && GOPROXY=off GOMAXPROCS=2 go test -race -p 1 -mod=readonly -vet=off -overlay "$out/$variant-overlay.json" ./internal/runtime/executor -run '^TestCodexConvergedWebsocketConcurrentExecutions$' -count=3 -timeout=60s) > "$out/$variant-race.log" 2>&1
done
for order in 'baseline candidate' 'candidate baseline' 'baseline candidate'; do
  for variant in $order; do
    "$out/$variant.test" -test.run='^$' -test.bench='^BenchmarkCodexDeviceFingerprintWebsocketReuse$' -test.benchtime=250x -test.count=1 -test.cpu=2 >> "$out/$variant-bench.log"
  done
done
python3 "$src/docs/codex-device-audit/convergence/ws/summarize_bench.py" "$out/baseline-bench.log" "$out/candidate-bench.log" > "$out/performance.md"
shasum -a 256 "$out"/probes/*.go > "$out/probes.sha256"
go version > "$out/go-version.txt"
