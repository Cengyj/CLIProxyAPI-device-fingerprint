# Bundled Codex management panel

The Docker image includes this verified single-file UI so the Codex fingerprint
selector is shipped with its backend. The source revision, upstream base, patch,
checksums, build version and test result are recorded in `manifest.json`.
`source.patch` contains all frontend changes relative to the stated upstream
base; the MIT license is included here and in the image.

The server prefers `MANAGEMENT_BUNDLED_PATH` when the panel repository is empty
or the default official repository. It ignores stale downloaded HTML in that
case and does not run the remote updater for the bundled file. The Dockerfile
sets this variable to `/usr/share/cliproxyapi/management.html`.

An explicit `MANAGEMENT_STATIC_PATH` or custom `management.panel-github-repository`
retains the existing external-panel behavior. To opt out of the image bundle,
clear `MANAGEMENT_BUNDLED_PATH`. `disable-control-panel` and Home mode still hide
the panel. Ordinary binaries without this environment variable keep their
previous behavior.

## Rebuild

Use a checkout of the frontend upstream base revision recorded in the manifest.
Apply `source.patch`, install with `bun install --frozen-lockfile`, then set
`VERSION` to the manifest's version and run `bun --bun run verify` with Bun 1.4.3.
Keep the frontend's `AGENTS.md` instructions. The build outputs one inline
`dist/index.html`; it must not require external script or stylesheet files.

After verifying the result, gzip the HTML with timestamp zero, update both
checksums and provenance, and review the generated artifact before committing.
Do not patch minified HTML or copy an unrelated published panel into this folder.

The image workflow checks the compressed checksum during build, then fetches
the actual `/management.html` response, compares it with the bundled file and
checks the authenticated four-mode capability header before publishing.
