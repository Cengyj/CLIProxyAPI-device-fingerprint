# Bundled Codex device controls

This directory vendors the source of **Cli-Proxy-API-Management-Center v1.29.5**, commit
`d4c948e95278cd73f8b9f9a1d949bb43f90cdd3d`. See `UPSTREAM.json` and the unchanged MIT
`LICENSE`. The import excludes upstream Git metadata. Nested `.github` files are retained
as upstream source and toolchain fixtures; GitHub does not run workflows in this nested
directory. Local changes
are maintained as source, not edits to minified JavaScript.

The local UI version is **v1.29.5-device**. It keeps the upstream React, Vite, Sass, Bun
lockfile, hash routing, and single HTML build. The version does not inherit the enclosing
Go repository's Git tag. The build retains the complete upstream MIT notice in its HTML.

## Build and bundle

Use Bun 1.4.3 from this directory:

```sh
bun install --frozen-lockfile
bun --bun run build:bundle
```

`build:bundle` runs tests, lint, TypeScript, and Vite, then copies the verified
`dist/index.html` to `../../internal/managementasset/bundle/management.html` for the Go
embed. Do not hand-edit either generated HTML file. `bun run build` only builds the
single HTML; the repository Docker build also builds this source before embedding it.
The pinned dependency lock must remain in sync with package changes.
`--bun` also runs package executables with Bun, avoiding a host application's bundled
Node runtime that may disallow native build dependencies. The Docker build can use
`bun run build` in its dedicated toolchain stage.

## Set the mode

- **Global default:** Configuration → Advanced → OAuth provider behavior → Codex →
  Fingerprint mode. Choose `off` or `device`, then use the page's **Save changes** and
  existing diff confirmation. Direct link:
  `management.html#/config?field=codexConvergenceMode`.
- **Credential override:** Authentication files → **View/Edit** → Fingerprint mode.
  Choose Inherit global default, `off`, or `device`, then use the editor's **Save**.
  The controls remain ordered **WebSockets → Use SIWC → Fingerprint mode → Excluded
  models**. There is no separate fingerprint button, modal, or save action.
- `off` is the default. `device` enables the related processing automatically for an
  actual ordinary Codex OAuth request. API-key and actual SIWC requests retain their
  existing paths; a credential containing SIWC data can still use outer OAuth.

| Global default | Credential choice | Ordinary OAuth mode |
| --- | --- | --- |
| off | Inherit | off |
| off | off | off |
| off | device | device |
| device | Inherit | device |
| device | off | off |
| device | device | device |

Inheritance is a configuration choice, not a third runtime mode. A missing, null, or
empty credential mode inherits; restoring inheritance writes JSON `null`, never
`"inherit"`. A global `off` does not override an explicit credential `device`.

## Save and reload boundaries

The global field participates in the existing visual/YAML draft. Visual saves apply
only changed fields through `/v8/management/config`; source editing uses
`/v8/management/config.yaml`. Diff confirmation reads a fresh snapshot. Conditional
writes use its strong ETag in `If-Match`; a visual plan chains the ETag returned by
each successful mutation. A conflict or an unavailable write receipt stops the plan
and returns to the existing draft recovery/review flow. A multi-operation visual
save is not one transaction and does not roll back already-applied fields.

The credential editor reads the safe `codex_convergence` summary from
`/v8/management/credentials`. When the mode changes, it rechecks that observation,
combines the mode with other edited fields into one
`PATCH /v8/management/credentials/fields`, and reads the summary back. An untouched
mode is omitted from the patch. The existing View/Edit JSON preview still loads the
auth file; the fingerprint observation does not add a separate token download or
replace the token document.

Closing or cancelling does not save. Failed writes retain the draft; a failed mode
readback is not reported as confirmed success. Connection/editor generations prevent
late reads from changing a reopened editor or triggering a write to another
connection. Missing reads, invalid modes, and ineligible credentials are shown as
unknown/unavailable rather than an invented `off` selection.

The credential fields endpoint has no conditional-write contract. Its preflight and
readback detect observed changes but are **not atomic compare-and-swap** against
external credential writers. This differs from conditional global configuration
writes.

Mode changes use the existing asynchronous hot reload; changing a mode does not
require a server restart. A successful save proves persistence, a successful GET
proves readback, and a subsequent model request proves runtime use. They are separate
evidence. In-flight work retains its request/connection snapshots; a later request
or reuse attempt must pass the existing policy and identity compatibility checks.
The UI does not promise that saving retroactively changes an active stream or WS
connection.

## Verification and evidence

Useful focused tests from this directory:

```sh
bun test tests/codexConvergenceApi.test.ts tests/codexConvergenceUi.test.ts \
  tests/authFileWeight.test.ts tests/visualConfigV8.test.ts \
  tests/configPatch.test.ts tests/configDocumentConcurrency.test.ts
```

These cover the six combinations, unknown/unavailable states, null inheritance,
untouched fields, combined credential edits, stale editor/connection guards, shared
configuration drafts, and conditional configuration writes. They do not replace
browser interaction or actual model-request captures. Use `bun run verify` for code
changes; documentation-only changes need content/link checks.

- [Current build and local-preview bindings](../../docs/codex-oauth-convergence/current/deployment/current-build.json)
  distinguish the latest model-request acceptance build from later UI-only artifacts.
- [Integrated settings acceptance](../../docs/codex-oauth-convergence/current/integrated-settings-20261206/FINAL_REPORT_CN.md)
  records the build18 six-combination capture, browser save/cancel/failure recovery,
  and a model request after browser edits.
- [Label update](../../docs/codex-oauth-convergence/current/integrated-settings-20261206/label-shortening/NOTE_CN.md)
  and [control order](../../docs/codex-oauth-convergence/current/integrated-settings-20261206/dropdown-order/NOTE_CN.md)
  record the later UI-only changes. Their original evidence scope is unchanged.
- [Current settings review](../../docs/codex-oauth-convergence/current/goal-review-20261206/settings/REVIEW_CN.md)
  records the conditional visual-save correction and the new versus reused evidence.
- [Filterable comparison report](http://127.0.0.1:55255/) retains historical failures
  and their build labels. A controlled upstream result is not an official account
  risk-control guarantee.
