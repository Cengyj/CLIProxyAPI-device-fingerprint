# Codex OAuth fingerprint convergence

This opt-in feature controls the application identity of requests sent with a selected **Codex OAuth credential**. SIWC is OAuth, but its request body contract remains separate. Codex API keys and other providers are excluded regardless of the requested model or the client's User-Agent.

The implementation and local laboratory verify outbound behavior. They do not establish acceptance by ChatGPT, identify how a real service counts devices, or promise cache, billing, or account-policy effects.

## Configuration

The canonical v8 global default is OAuth-only:

```yaml
oauth:
  providers:
    codex:
      fingerprint:
        mode: off
        identity-profile: isolated-v2
```

Allowed modes are `off`, `device`, `session`, and `full`, with surrounding whitespace removed. Uppercase spellings, unknown values, and incorrect types are rejected. Missing configuration means `off`. Invalid config reloads keep the previous valid snapshot; an invalid selected credential returns a diagnostic error instead of silently sending as `off`.

A Codex OAuth credential can override the default:

```json
{
  "type": "codex",
  "codex_fingerprint": {
    "mode": "session",
    "identity_profile": "isolated-v2",
    "seed": "00112233-4455-6677-8899-aabbccddeeff",
    "algorithm_version": 1
  }
}
```

This example contains synthetic identity material and is **not** a complete login credential. Existing access/refresh tokens and other required credential fields are retained.

Priority is credential mode > global mode > `off`. An absent or null credential object/mode inherits the global setting. An explicit credential `off` overrides an enabled global setting. `installation_id` is an optional credential-only override; it accepts 1–256 visible ASCII header characters without surrounding whitespace or control characters. It overrides installation derivation in all enabled modes and still requires a ready seed.

| Capability | off | device | session | full |
|---|---|---|---|---|
| Existing CLIProxyAPI request processing | Existing path | Existing path plus convergence | Same | Same |
| Shared application profile | No intervention | Enabled | Enabled | Enabled |
| Installation I | Existing behavior | Stable per credential | Stable per credential | Stable per credential |
| External session S | Existing behavior | Stable account/caller mapping of existing sources | Stable per seed | Stable per seed |
| External thread T | Existing behavior | Account/caller mapping of existing sources | Derived from seed, account, caller and original sources | T = S |
| External window W | Existing behavior | Map existing values, preserve proven T + `:0` relation | T + `:0` | S + `:0` |
| Turn U and start time | Existing behavior | No added turn | Fresh per logical turn | Fresh per logical turn |
| Local scheduling, execution sessions, response ownership | Existing rules | Existing rules | Existing rules | Existing rules |

`off` is a gate around the existing construction and transport paths. It does not initialize or repair seed, allocate fingerprint snapshot storage, or change the old cloaking policy. The comparison page offers only the three enabled modes; off remains a separate baseline regression.

The older `disable-codex-cloaking` switch controls the existing cloaking code. Explicitly enabling fingerprint convergence selects the new application profile even when old cloaking is disabled. Explicit operator auth/model header overrides still win over the new profile, and payload configuration still wins over built-in body convergence. Such intentional differences must be classified as explicit overrides in the laboratory.

## Choosing a mode

The default is `off`. Enable a mode only for selected Codex OAuth credentials. The credential's explicit `off` always wins over an enabled provider setting. Client format, model, inbound API key and User-Agent never enable convergence.

| Choose | Example | What stays distinct | Trade-off |
|---|---|---|---|
| `device` | Several editors share a credential. Each editor keeps its own task tree. | Existing sessions, threads and branches in their account and caller scope. A missing session or turn stays absent. | One installation can expose many sessions. Choose `session` if the separate sessions should share a stable S. |
| `session` | A team runs several workspaces or child tasks in parallel. | Independent task threads inside one seed-scoped session. A change to the cache or tool list alone keeps T. | Switching logical sources can change T. With no task source, T falls back to S. Choose `device` to preserve client session structure. |
| `full` | A dispatcher owns each response and tool chain independently and explicitly wants one external thread. | Operations, actual response ownership, caller-scoped caches and bound connections. | S and T cannot identify a task. Use `session` if any consumer relies on a distinct external thread. |

For example, send `Session-Id: P`, `Thread-Id: T`, and the same explicit cache P. Change only the task session in `client_metadata` from P to C1 to C2. Device exposes three mapped sessions and one supplied thread. Session exposes one S and three T values. Full exposes one S with T=S. All three keep the inherited cache stable. A change to K or another authenticated caller separates that cache.

Change the provider default or a credential override at a new operation boundary. A bound WebSocket can finish using its original snapshot. Start a new independent operation to adopt the new policy. Never reset the seed to change modes.

## Versioned identity projection and migration

Enabled modes default to `isolated-v2`. The global `identity-profile` setting and credential `codex_fingerprint.identity_profile` accept `isolated-v2` or `legacy-v1`. A nonempty credential profile overrides the global profile. Mode remains independently gated and defaults to off. Existing seed and algorithm version 1 remain valid. I and S retain their original seed domains. Updating the projection does not write or reset seed.

`isolated-v2` first binds the selected account and authenticated caller, then projects endpoint carriers. Account metadata uses `account_id` and `chatgpt_user_id`, with the persistent seed as fallback only when both are absent. Rows for the same actual account share this namespace. I/S still belong to the credential seed domain, so independent seeds retain distinct installation/session identities. A complete credential/seed copy intentionally preserves I/S. Different account metadata isolates cache and association even when seed is copied. Caller scope comes from the existing captured usage/auth context or authenticated `userApiKey`, never an arbitrary inbound identity header.

Device maps existing nonempty string session/thread/window/turn/request values in separate account/caller/kind domains. Effective original sources synchronize known string aliases. Null, blank and non-string device values keep their types. It adds no source-free session or turn. Existing header-only signals can be relocated into ordinary Responses metadata before legacy headers are removed. Embedded S0 is a v2 fallback after ordinary headers and flat metadata, before explicit logical execution context. Business input, schema and tool arguments are not traversed.

Session retains stable I/S. For a single task with an original S0 or T0, T is `ID("thread-isolated-v2", namespace, caller, S0, T0)`. A consistent parent header P can carry a distinct task C in flat or embedded body metadata. In that case T is `ID("thread-fork-isolated-v2", namespace, caller, P, C, T0)`. Both use the seed HMAC and retain empty source slots. With neither source T=S. Full always uses T=S. Both set W=T+`:0` and use one clock sample for U and its millisecond timestamp.

Namespace encoding prefixes each UTF-8 part with its 32-bit big-endian byte length. The account key is SHA256 of parts `cliproxyapi:codex-account:v2`, account, user; fallback uses `cliproxyapi:codex-account-seed:v2`, canonical seed. Caller hash is SHA256 of `cliproxyapi:codex-caller:v2`, authenticated caller. A field UUID shape is the first 16 bytes of HMAC-SHA256(account key, parts `cliproxyapi:codex-namespace:v2`, caller hash, kind, original), with v4/variant bits set. A separate association domain `cliproxyapi:codex-upstream-association:v2` yields the first eight bytes as 16 lowercase hexadecimal characters. Original string identity values are trimmed. These constructions are deterministic.

In `isolated-v2`, explicit or inherited strings and gateway defaults (logical session, socket, content or caller) all use the independent `prompt-cache` namespace. Replacing the logical default with S would combine unrelated callers. A coincidentally equal cache value never establishes a branch. Non-string and blank explicit keys cannot create a cache association. Payload rules can replace or delete the final key.

Ordinary non-SIWC HTTP Responses derive `conversation_id` from the original cache source or the selected session source. Device uses that association for `session_id` and removes legacy session, thread and request headers after migrating supported input carriers. Session and full use S for `session_id`. An association hint is distinct from a logical task or socket owner.

Traditional `/responses/compact` keeps the conversation history and supported continuation fields. It removes request cache fields, top-level identity aliases, conversation ID, client metadata, store and stream before final payload rules. It sends one `session_id` association using the original session, then the conversation header, then the original cache source. Without a source, it uses S only where S already exists. The ordinary conversation, thread, window, installation, request and turn-metadata headers are omitted. Ordinary Responses, compact and fresh WebSocket handshakes default to `remote_compaction_v2` when no capabilities are declared. A real trigger in the final ordinary input ensures the token is present. Existing nonempty lists otherwise retain their tokens. SIWC and direct images retain their own endpoint rules. Explicit credential and model headers remain final.

Rollback requires setting `identity-profile: legacy-v1`, globally or per credential. Existing active or response-bound WS chains keep the projection used at connection establishment and adopt a changed profile at a safe new operation. A caller/account change cannot adopt an already-bound v2 chain. The connection key includes projection, namespace and caller in addition to its prior exact stable header comparison. Reset remains an explicit seed rotation guarded by the reviewed generation. Profile rollback and seed reset are separate operations.

The legacy source formulas and carrier policies below describe `legacy-v1` where they differ from this section. I/S, U/time, seed persistence and the user payload barrier are common to both profiles.

## Identity persistence and reset

Seed is a canonical lowercase, nonzero UUID stored in the credential. It is permanent identity material, not an access token, cache entry, filename hash, or runtime Auth ID. `algorithm_version` is integer `1`; other versions are rejected. Normal status and comparison views must not expose a real seed. Exporting or backing up the complete credential deliberately preserves it.

The selected credential lifecycle initializes a missing seed on its first applicable enabled execution. It takes the existing in-process and inter-process credential file locks, rereads the current file, generates once while holding the lock, writes through a synced temporary file and atomic rename, and only then publishes identity to request construction. Missing seed plus read-only/unwritable storage is a readiness error. A preprovisioned valid seed works without a write, including on read-only credentials. Local token counting does not initialize identity.

The file transaction is tested with concurrent goroutines and independent subprocesses. It is **not distributed CAS**. Postgres, object-store, Git, memory, and Home-dispatched credentials must carry a preprovisioned seed; this implementation does not initialize permanent identity through a local mirror of a remote store. Coordinate remote seed creation/reset through the backend's own atomic operational process.

For a selected file-looking credential with a missing seed, the manager checks its authoritative `Store` through the optional `CodexFingerprintStore.CodexFingerprintSourceKind` capability. The built-in file store opts into locked local initialization; the Postgres, object and Git stores identify their remote backend even when a file watcher labels the mirror as a file. A configured custom store without this capability requires a preprovisioned seed. SDK managers with no store retain explicit local-file lifecycle support. This check occurs only after the enabled OAuth and missing-seed gates: ready credentials, off, API keys, other providers and local token counting do not query the capability or add identity I/O. It does not change the shared watcher or store classification used by other features.

Ordinary token refresh patches preserve fingerprint metadata. File persistence protects the committed seed and algorithm version against deletion or rollback by stale Auth snapshots. Runtime result, preparation, refresh, and metadata saves preserve the file's fingerprint configuration and custom headers while a watcher update is pending; explicit credential configuration updates still apply their edits. An invalid file edit stays on disk for correction and cannot replace the last valid runtime fingerprint configuration through a request-result save. Mode and installation settings remain editable. The identity generation tag is a one-way digest of seed and installation override; refreshing tokens or switching mode does not rotate it. Changing the override or explicitly resetting seed changes generation.

Identity preservation rules:

- Restart, token refresh, credential rename, unrelated config edits, switching enabled mode, and temporary off/on preserve seed.
- Copy/import/export of a **complete** credential preserves seed and therefore identity by default. Copying only tokens does not copy identity.
- Backup/restore preserves the identity stored in the backup. Do not restore an old backup over a newer explicit reset without intending to restore that older identity.
- An ordinary runtime save cannot rotate a committed seed. Use the explicit reset operation.
- An old active turn retains the identity snapshot with which it started. New executions adopt the new generation after the credential update is published.

Inspect a local file without printing seed or tokens:

```bash
go run ./cmd/codex-fingerprint-identity --file /absolute/path/to/codex-auth.json
```

The output includes `ready`, `generation`, `algorithm_version`, and whether an installation override exists. `mode_without_global_config` evaluates only the credential; the tool does not load the server's global config. Reset requires the reviewed generation and checks it again under the file lock:

```bash
go run ./cmd/codex-fingerprint-identity \
  --file /absolute/path/to/codex-auth.json \
  --action reset \
  --expected-generation GENERATION_FROM_STATUS
```

A stale generation, read-only file, entropy failure, or failed persistence returns an error. No temporary identity is sent. The command does not alter global mode and does not add a gateway debug endpoint. Keep credential files and backups protected as existing OAuth secrets.

## Version 1 derivation and source rules

The deterministic identifier function uses the seed's 16 UUID bytes as the HMAC-SHA256 key:

```text
prefix = UTF8("cliproxyapi:codex-fingerprint:v1") + 0x00
part(x) = uint32_big_endian(length_in_UTF8_bytes(x)) + UTF8(x)
digest(kind, values...) = HMAC_SHA256(seed_bytes,
    prefix + part(kind) + concat(part(values)))
ID = first 16 digest bytes, with RFC variant and UUID-v4-compatible shape bits
I = credential installation_id override, otherwise ID("installation")
S = ID("session")
```

These are deterministic UUID-shaped identifiers, not randomly generated UUIDv4 values. The format is a compatibility choice and does not claim to reproduce an official client's algorithm. Independent fixed vectors cover the domain, UUID byte order, UTF-8 byte lengths, empty parts, NUL bytes, truncation, and version/variant bits.

Original inputs are captured before translation. Spelling, transport, tool list and cache value are excluded from the thread salt. The first trimmed value selects a header source. On v2, additional contradictory session values disqualify a branch.

1. S0 uses `session-id`, then `session_id` headers, body metadata, then root aliases. Isolated v2 next tries embedded header and body metadata. An explicit logical execution session is the last fallback.
2. T0 uses `thread-id`, then `thread_id` headers, body metadata, v2 root aliases and embedded header or body metadata. Existing aliases are synchronized. V2 root session and thread keys migrate to allowed metadata and are removed from the root.
3. V2 accepts a branch only when there is a direct session header, all parent carriers (including the root and header metadata) agree, and the body task metadata supplies one unambiguous, distinct value. A contradictory third value or competing spellings within a group fall back to the selected source. These roles preserve task separation without granting ownership. They cannot prove real ancestry. Legacy v1 uses `ID("thread", S0, T0)` when T0 exists and `ID("thread", S0)` for S0 alone.
4. W=T+`:0`; external `x-client-request-id` follows T and is never an internal unique request key.
5. Session/full U is UUIDv7 from cryptographic randomness. Its timestamp and `turn_started_at_unix_ms` share one clock sample. Entropy failures return errors.

The immutable snapshot carries selected credential identity/generation, mode, I/S/T/W/U, start time, source decisions, and application profile IDs. Headers, body, and embedded metadata share that snapshot. Same-credential transport retries reuse it. A different credential is resolved from original business inputs. A genuinely separate compaction generation has a suboperation snapshot; serialization alone does not create a new turn.

## Managed carriers and business boundaries

The central field registry is `helps.CodexFingerprintFields()`. It describes protocol identity carriers, not recursively searchable business data:

| Kind | Header carriers | `client_metadata` carriers | Existing embedded metadata |
|---|---|---|---|
| Installation | `x-codex-installation-id` | `x-codex-installation-id`, `installation_id` | `installation_id`, existing `x-codex-installation-id` |
| Session | `session-id`, `session_id` | `session_id`, `session-id` | `session_id`, existing `session-id` |
| Thread | `thread-id`, `thread_id` | `thread_id`, `thread-id` | `thread_id`, existing `thread-id` |
| Window | `x-codex-window-id` | `x-codex-window-id`, `window_id` | `window_id`, existing `x-codex-window-id` |
| Turn/time | No invented turn headers | `turn_id`, existing `turn-id`, `turn_started_at_unix_ms` | Same |
| Request correlation | `x-client-request-id` | `x-client-request-id`, existing `client_request_id` | Existing `x-client-request-id`, `client_request_id` only |
| Application profile | `User-Agent`, `originator`, `version` | No inferred body aliases | No inferred embedded aliases |

Known aliases already present are synchronized. Required canonical carriers are added only for regular Responses endpoints that allow them. Unknown members of valid metadata objects survive. These endpoints can repair malformed outer metadata to the current mode's minimum object. Restricted contracts (SIWC, compact, direct images, and steer) only rewrite existing known outer fields; they preserve absent, unknown-only, or malformed outer metadata and never add canonical siblings. An explicitly supplied embedded metadata carrier can still be normalized or rebuilt to the mode minimum; an absent embedded carrier is never created. Duplicate managed JSON identity keys are rejected in enabled modes because path mutation cannot unambiguously remove conflicting raw duplicates. Duplicate business keys outside these scopes retain existing behavior. Embedded header JSON uses ASCII JSON escapes for Unicode, preserving its decoded value without invalid header bytes.

In `legacy-v1` only, a proven gateway logical-session default can use S in session and full modes. Client-supplied and inherited keys retain their existing values. V2 consistently applies the independent account and caller cache namespace to nonblank strings. The final payload configuration remains authoritative.

The public Responses WebSocket assigns each downstream socket an internal execution ID. It can scope a socket cache but never serves as the task's session source. An explicit logical session, Claude scope or protocol carrier can identify a thread. A parent routing marker alone cannot establish cache inheritance. Handshake associations do not replace response ownership.

The content-derived fallback is recorded as `gateway-derived-default`. It does not establish a logical thread. Legacy v1 preserves its value; isolated v2 applies the independent account/caller cache namespace.

Business-body `conversation_id`, `previous_response_id`, response IDs, turn-state, tool call IDs, encrypted reasoning/replay identifiers, and real parent/child ownership retain their existing rules. Header association follows the selected projection described above. Authorization, account identity, Host, SNI, model selection, thinking, routing, feature/beta declarations, tools, instructions, and streaming behavior retain their protocol and credential roles.

Enabled Codex OAuth additionally guards known foreign `X-Codex-Turn-State` echoes. Successful HTTP 2xx and actual WS/live/sideband 101 headers record observed upstream issuance, independently for each exact opaque value and trusted API-key caller scope. The owner is the account/user pair when available, otherwise the already-provisioned permanent seed. Anonymous SDK callers use an explicit default scope. Unknown, expired, evicted and multi-owner ambiguous values pass through; same-owner values remain byte-preserved. Only HTTP SP/HTAB padding is ignored for lookup. The guard examines every value and casing variant, runs before final explicit auth/model headers, and never injects or rewrites the blob. This process-local lazy LRU holds at most 4,096 digest records for 30 minutes and does not persist state. Off, API-key and other-provider paths do not access it. Recording accepted upstream headers does not assert downstream delivery; different blobs from abandoned attempts cannot replace each other's owner. Seed, identity/profile versions and TLS parameters are unchanged by this guard.

The body ordering is original source capture → existing translation/normalization/cache preparation → fingerprint → user payload finalizer exactly once → serialization/compression/transport framing/read-only validation → send. Header finalization runs after legacy cloaking and before explicit auth/model overrides. No business-field restoration is allowed after payload configuration.

## Application profile and transport

All enabled modes use `codex-tui-0.154.0-v1`: the fixed existing-project-derived User-Agent, `originator: codex-tui`, and `version: 0.154.0`. The User-Agent is intentionally stable across host operating systems:

```text
codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)
```

All four modes use the original endpoint transport, including existing proxy, certificate, TLS and ALPN settings. The HTTP observer handles only response turn state. Responses WS and Live use their original dialers. Reused sockets have no new handshake.

In isolated-v2, leading blank values of repeated identity headers are skipped. The first nonblank value in the preferred spelling wins. Contradictory parent values, including repeated embedded headers, prevent a body alias from establishing a fork. Thread conflicts retain the selected thread. The legacy profile retains first-value selection.

For an idle reusable WebSocket, stable handshake metadata participates in the connection key. JSON numbers retain their exact spelling. Object member order is normalized for ordinary metadata, while arrays and occurrences of duplicate names stay ordered. The three per-turn members at the root of turn metadata are excluded. Unknown stable members, including nested members with a turn-like name, participate. Malformed values and deeply nested subtrees use conservative byte comparisons. A response already bound to a socket finishes with its original handshake.

The feature does not install a shared global transport or new background pool. HTTP retains the existing Codex one-connection-per-request policy, including HTTP/2 capability. WS retains its existing execution-session connection reuse.

## Protocol coverage and evidence

The executable source audit, coverage matrix, receiver observations, provenance, and comparison page live under `codex-fingerprint-lab/`. Actual run reports distinguish executed, failed, not executed, unsupported, and not applicable paths. A local receiver result is evidence of the bytes the proxy sent, with the recorded synthetic credential and environment.

Ordinary Responses and compatible translated inputs share the Codex finalization adapter. Compact, direct JSON/multipart images, SIWC, and arbitrary live/capability requests have distinct body contracts: a common application profile does not authorize inserting Responses metadata into them. CountTokens is local and produces no upstream identity observation. OAuth login/refresh/callback are credential acquisition, not inference identity injection.

Arbitrary SDK HTTP requests capture their original managed headers once and keep one snapshot across `NewHttpRequest`/`PrepareRequest` followed by the first send. Repeating `Manager.PrepareHttpRequest` with a new caller context retains only the request-owned fingerprint state; cancellation and other context values come from the new caller. Their body is untouched. A retry using the prepared request context or an explicit matching fingerprint operation retains the turn. After a completed send, supplying a fresh external context starts a new logical execution and adopts current mode; restoring original managed carriers prevents active identities from leaking into off/API-key sends. Construct a fresh request for a new business operation, as required for consumed HTTP bodies generally.

Supplying a distinct, explicit fingerprint operation to a prepared SDK request starts a new turn using the original managed headers. Sending again with the same explicit operation retains that turn, including when the caller derives its context from the previous request.

Each operator `VerifyInference` invocation owns an isolated fingerprint operation and uses its generated verification session as a proven logical source. Same-credential refresh retries and stream-to-nonstream fallback keep that operation; a separate probe receives a new turn. Session mode retains the probe's logical session distinction, while full mode converges its external thread. A caller's existing turn, internal child association, and WebSocket connection pin cannot become the new probe's state. Default off, credential off, API-key, and other-provider probes allocate no new fingerprint registry.

WS handshake identity and per-message identity are separate. Later create frames can carry a new U without resending handshake headers. Each explicit create also starts a fresh parent operation for a local compaction summary; the summary has its own retry-stable child U and parent association. Internal summaries retain their active parent's stable identity while a configuration update waits for a safe boundary. Steer reuses the active turn and control messages retain their own contracts. Actual connection compatibility uses final handshake headers and profile plus existing credential/target/proxy/SIWC partitioning. Stable execution sessions and response continuation remain distinct even when full mode shares external T.

Hot-update application must be evaluated at a safe turn/connection boundary. A bound response chain may retain its original mode/generation until it ends; this is pending adoption, not a claim that its already-sent handshake has changed. The run report records observed behavior and limits. Unsupported routing combinations are not added to make a test matrix appear complete.

Home's existing Auth metadata envelope preserves `codex_fingerprint` without a new dispatch schema. Home must provide a seed; the execution node cannot claim distributed initialization guarantees. A metadata round-trip regression covers this contract.

Home redispatch and stream bootstrap attempts retain request-owned per-credential snapshots using the existing execution lifecycle object. This storage is created lazily after an enabled OAuth selection. It does not enable or alter continuity scheduling policy, and token-count/off/API-key/other-provider negative controls allocate no fingerprint operation.

An operator `VerifyInference` probe owns a fresh fingerprint operation and uses
its generated logical session as a trusted source. Independent session-mode
probes therefore retain distinct external threads; full mode still uses T=S.
The probe keeps U across same-credential 401 refresh, receipt-backed refresh
replay, and its supported SDK fallback. A caller's prepared inference context
cannot donate its existing turn, child association, or connection pin to a new
probe. OAuth grant acquisition remains outside inference identity injection.

When an SDK caller reuses a prepared HTTP request with a new context,
`Manager.PrepareHttpRequest` preserves only the Codex request-owned capture
before replacing the context. The new caller's cancellation and values remain
authoritative. Repreparing for another credential, off, or an API key restores
managed original headers before resolving the new policy. A fresh context after
a send starts a new logical operation; an explicit matching operation or the
prepared request context identifies a retry. An unsent prepared request retains
its pending turn snapshot.

## Implementation and upstream review

The latest measured behavior and limitations are recorded in the laboratory's [round3 report](../codex-fingerprint-lab/reports/round3/ROUND3_REPORT_CN.md), [completion audit](../codex-fingerprint-lab/reports/round3/completion-audit.json), [canonical evidence index](../codex-fingerprint-lab/reports/round3/canonical-index.json), and [protocol dispositions](../codex-fingerprint-lab/reports/round3/protocol-delivery.json). Round3 fixes Chat JSON-mode mapping and exact native output-budget minimum classification in the normal adaptation layer. It does not change the fingerprint algorithms, permanent seeds, TLS profile or connection strategy. The current comparator keeps raw bytes, exact numeric lexemes, typed parent/leaf nodes, equality and independent own-side contracts separate. These measured reports retain unverified/external states and supersede historical acceptance counts; this design document remains the contract reference.

Configuration remains in `internal/config`; permanent identity and file merge/reset remain in `internal/auth/codex` and `sdk/cliproxy/auth`; deterministic policy, field registry, and snapshots remain Codex-specific under `internal/runtime/executor/helps`. Executors call the adapter immediately before their existing payload barrier and final header override stages. No translator-only refactor or deprecated management feature is introduced.

Review must preserve the off gate, seed commit-before-publish rule, protocol-specific body allowance, final payload priority, retry snapshot lifetime, and independent local execution/continuation state. Changing the application/TLS profile or derivation algorithm requires an explicit version change and renewed receiver evidence. See laboratory reports for the exact source/dependency/binary identities and actual acceptance status rather than treating this design document as a test result.
