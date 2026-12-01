#!/bin/sh
# Compare the same probes against the frozen starting tree and current CPA.
set -eu
base=$(cd "${1:?frozen baseline directory}" && pwd)
out=${2:?new evidence directory}
mkdir "$out"
out=$(cd "$out" && pwd)
src=$(cd "$(dirname "$0")/../../.." && pwd)
mkdir "$out/probes"
for name in codex_session_chat_conversation_test.go codex_session_http_bench_test.go codex_session_fallback_test.go; do
  cp "$src/internal/runtime/executor/$name" "$out/probes/$name"
done
python3 - "$base" "$src" "$out" <<'PY'
import json,pathlib,sys
base,src,out=map(pathlib.Path,sys.argv[1:])
for variant,tree in [('baseline',base),('candidate',src)]:
    replacements={str(tree/'internal/runtime/executor'/p.name):str(p) for p in (out/'probes').iterdir()}
    (out/(variant+'-overlay.json')).write_text(json.dumps({'Replace':replacements}))
PY
for variant in baseline candidate; do
  tree="$src"
  if [ "$variant" = baseline ]; then tree="$base"; fi
  (cd "$tree" && GOPROXY=off GOMAXPROCS=2 go test -c -p 2 -mod=readonly -trimpath -buildvcs=false -overlay "$out/$variant-overlay.json" -o "$out/$variant.test" ./internal/runtime/executor) > "$out/$variant-build.log" 2>&1
  shasum -a 256 "$out/$variant.test" >> "$out/binaries.sha256"
  result=0
  "$out/$variant.test" -test.run='^TestCodexSession(Chat|CompressionReceiver|ReselectionUsesOriginalTurn)' -test.v -test.count=1 -test.timeout=60s > "$out/$variant-receivers.log" 2>&1 || result=$?
  printf '%s\t%s\n' "$variant" "$result" >> "$out/status.tsv"
  if [ "$variant" = candidate ] && [ "$result" -ne 0 ]; then exit "$result"; fi
done
for order in 'baseline candidate' 'candidate baseline' 'baseline candidate'; do
  for variant in $order; do
    "$out/$variant.test" -test.run='^$' -test.bench='^BenchmarkCodexSessionHTTPReceiver$' -test.benchtime=200x -test.count=1 -test.cpu=2 >> "$out/$variant-bench.log"
    "$out/$variant.test" -test.run='^$' -test.bench='^BenchmarkCodexSessionChatRoot$' -test.benchtime=1000x -test.count=1 -test.cpu=2 >> "$out/$variant-chat-bench.log"
  done
done
python3 "$src/docs/codex-device-audit/convergence/ws/summarize_bench.py" "$out/baseline-bench.log" "$out/candidate-bench.log" > "$out/performance.md"
shasum -a 256 "$out"/probes/*.go > "$out/probes.sha256"
go version > "$out/go-version.txt"
