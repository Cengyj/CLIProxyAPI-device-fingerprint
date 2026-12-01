#!/bin/sh
# Create an independent copy of the fixed baseline and run both named test binaries.
set -eu
out=${1:?new output directory}
mkdir "$out"
out=$(cd "$out" && pwd)
src=$(cd "$(dirname "$0")/../../../.." && pwd)
tests=internal/runtime/executor
base="$out/baseline-source"
mkdir "$base"
git -C "$src" archive 371ad7f58ba59c9636e6ad46e8a611ad07c340ac | tar -x -C "$base"
for probe in codex_websockets_http_continuation_test.go codex_device_fingerprint_websocket_bench_test.go codex_session_http_bench_test.go; do
  cp "$src/$tests/$probe" "$base/$tests/"
done
# The two candidate-only tests call a new private owner checker. Both binaries
# expose the same receiver and benchmark functions.
awk '/^\/\/ Different downstream executions/{omit=1} /^\/\/ A direct SDK invocation/{omit=0} !omit' "$src/$tests/codex_websockets_convergence_test.go" > "$base/$tests/codex_websockets_convergence_test.go"
# The chat-only unit test checks a private root type introduced by the patch.
awk '/^func TestCodexSessionChatRootIgnoresCacheAndRequestID/{exit} !/".*\/internal\/runtime\/executor\/helps"/' "$src/$tests/codex_session_fallback_test.go" > "$base/$tests/codex_session_fallback_test.go"
for variant in baseline candidate; do
  checkout="$src"
  if [ "$variant" = baseline ]; then checkout="$base"; fi
  (cd "$checkout" && GOPROXY=off GOMAXPROCS=2 go test -c -p 1 -mod=readonly -vet=off -trimpath -buildvcs=false -o "$out/$variant" "./$tests")
  shasum -a 256 "$out/$variant" >> "$out/binaries.sha256"
  for group in receiver public-http 426 101 http; do
    case "$group" in
      receiver) selector='^TestCodexWebsocketConvergenceReceiver$' ;;
      public-http) selector='^TestCodexPublicWebsocketHTTPContinuation$' ;;
      426) selector='^TestCodexWebsocketHTTPUpgradeRetryIdentity$' ;;
      101) selector='^TestCodexWebsocketConvergedHandshakeBeforeFrame$' ;;
      http) selector='^TestCodexSession(CompressionReceiver|ReselectionUsesOriginalTurn|ChatRootIgnoresCacheAndRequestID)$' ;;
    esac
    status=0
    (cd "$checkout/$tests" && "$out/$variant" -test.run="$selector" -test.v -test.count=1) > "$out/$variant-$group.log" 2>&1 || status=$?
    echo "$variant $group status $status" >> "$out/results.txt"
    if [ "$variant" = candidate ]; then test "$status" = 0; else test "$status" = 1; fi
  done
done
(cd "$src/$tests" && "$out/candidate" -test.run='^TestCodexConvergedWebsocket(ControlOwner|PreviousOwnership)$' -test.v -test.count=1) > "$out/candidate-owners.log" 2>&1
# Alternate which version runs first and keep the same CPU, inputs and
# iteration counts. Independent invocations each report their percentiles.
for order in 'baseline candidate' 'candidate baseline' 'baseline candidate'; do
  for variant in $order; do
    checkout="$src"
    if [ "$variant" = baseline ]; then checkout="$base"; fi
    (cd "$checkout/$tests" && "$out/$variant" -test.run='^$' -test.bench='^BenchmarkCodexDeviceFingerprintWebsocketReuse$' -test.benchtime=250x -test.count=1 -test.cpu=2) >> "$out/$variant-bench.log"
    (cd "$checkout/$tests" && "$out/$variant" -test.run='^$' -test.bench='^BenchmarkCodexSessionHTTPReceiver$' -test.benchtime=200x -test.count=1 -test.cpu=2) >> "$out/$variant-http-bench.log"
  done
done
(cd "$src" && GOPROXY=off GOMAXPROCS=2 go test -mod=readonly -race -vet=off -p 1 ./internal/runtime/executor ./sdk/api/handlers/openai -run 'CodexConvergedWebsocket|CodexWebsocketConvergenceReceiver|CodexPublicWebsocketHTTPContinuation|CodexWebsocketHTTPUpgradeRetryIdentity|CodexWebsocketConvergedHandshakeBeforeFrame|DeviceFingerprintWebsocketNewHandshakeIdentity|WebsocketPreviousAfterLoss|ResponsesWebsocketXAIWebsocketPassthroughKeepsNativeIncrementalRequest' -count=2) > "$out/race.log" 2>&1
