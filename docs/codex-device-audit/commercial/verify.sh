#!/bin/sh
# Run from the CPA repository root. Preserve every result, including failures.
set -u
out=${1:?new output directory}
mkdir "$out" || exit 1
out=$(cd "$out" && pwd)
failed=0
status() {
  code=$2
  printf '%s\t%s\n' "$1" "$code" >> "$out/status.tsv"
  if [ "$code" -ne 0 ]; then failed=1; fi
}
feature_packages='./internal/config ./internal/api/handlers/management ./internal/watcher ./internal/watcher/diff ./internal/watcher/synthesizer ./internal/auth/codex ./internal/runtime/executor/helps ./internal/runtime/executor ./sdk/api/handlers/openai ./sdk/auth ./sdk/cliproxy ./sdk/cliproxy/auth ./sdk/cliproxy/session ./internal/cache'
# Include the session/full, original-turn, response-control and per-attempt tool
# tests as well as device-era tests. Matching Codex also includes the selected
# SIWC, refresh and replay regressions, whose names do not mention fingerprints.
feature='Codex|Responses(Websocket|.*Interrupt|Steer)|PrepareRequestAfterAuthPreservesOriginalRequestSession'
printf '%s\n' "packages=$feature_packages" "feature=$feature" > "$out/selectors.txt"
barriers='^(TestPayloadRulesMatchFinalBodyAndTrackPaths|TestFinalizePayloadDocCrossMethodPipeline|TestCodexSessionInstructionsHTTP|TestCodexSessionInstructionsWebsocket|TestCodexDuplexSteerPayloadBarrier)$'
ws='ManagerRemove_ClosesOnlyRemovedAuthWebsocketSessions|WebsocketCompressionRoundTrip|CodexWebsocketUpgradeRequiredDoesNotFallbackToHTTPWithLifecycle|CodexWebsocketsExecutor_CloseAllReleasesSessions|InterruptExecutionSessionCompletesDuringAuthCheck|CodexWebsocketWriteLoss'
race="$feature|$ws|CodexRefresh|MergeRefreshed|FileTokenStoreCodex|CredentialRefreshPatch|RefreshReceiptFollows|MergeExistingAuthMetadata|ConfigReload|GitTokenStoreCorruptionRecovery"
go test -mod=readonly -json -count=1 ./... > "$out/full.jsonl" 2>&1
status full "$?"
go test -mod=readonly -json -count=1 $feature_packages -run "$feature" > "$out/device.jsonl" 2>&1
status device "$?"
go test -mod=readonly -json -count=1 ./internal/runtime/executor/helps ./internal/runtime/executor -run "$barriers" > "$out/barriers.jsonl" 2>&1
status barriers "$?"
go test -mod=readonly -race -json -count=1 $feature_packages ./internal/store -run "$race" > "$out/race.jsonl" 2>&1
status race "$?"
go test -mod=readonly -race -json -count=1 ./internal/auth > "$out/race-auth.jsonl" 2>&1
status race-auth "$?"
go test -mod=readonly ./internal/runtime/executor/helps -run '^$' -fuzz '^FuzzCodexDeviceFingerprintPayload$' -fuzztime=30s -parallel=3 > "$out/fuzz.txt" 2>&1
status fuzz "$?"
go vet -mod=readonly $feature_packages ./internal/auth ./internal/store > "$out/vet.txt" 2>&1
status vet "$?"
go build -mod=readonly -o "$out/server" ./cmd/server && shasum -a 256 "$out/server" > "$out/native.sha256"
status build "$?"
if [ -f "$out/server" ]; then rm "$out/server"; fi
git diff --check > "$out/whitespace.txt" 2>&1
status whitespace "$?"
exit "$failed"
