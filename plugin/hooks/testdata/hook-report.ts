// Session reports exactly as internal/hook writes them to state/sessions/<session id>.json.
// register.test.ts builds every report it feeds the mod from these, and internal/hook's
// TestReportFixture runs the hook and requires the same keys, types and values (at, ms and cli
// aside, which depend on the run). Keep each object strict JSON, closed by a line holding only }.
// Not part of the plugin: scripts/package.sh leaves testdata/ out of the zip.

// A Desktop CLI that runs through this build's shim, reading the hook's config directory.
export const HOOK_REPORT = {
  "v": 1,
  "at": "2026-12-14T05:00:00Z",
  "build": "0.1.0+3c91ecc",
  "source": "startup",
  "surface": "desktop",
  "cli": "/Users/you/Library/Application Support/Claude/claude-code/2.1.345/e2e7c90ab5e3/claude.app/Contents/MacOS/claude.real",
  "key": "2.1.345-e2e7c90ab5e3",
  "marker": {
    "present": true,
    "state": "ours",
    "valid": true,
    "v": 1,
    "schema": 1,
    "pid": 4242,
    "build": "0.1.0+3c91ecc",
    "mode": "rewrite",
    "why": "ok",
    "sameDir": true
  },
  "action": "none",
  "step": "",
  "error": "",
  "ms": 12
}

// The marker of a CLI that carries none: no sameDir, since there is no dir to compare.
export const HOOK_MARKER_NONE = {
  "present": false,
  "state": "none",
  "valid": false,
  "v": 0,
  "schema": 0,
  "pid": 0,
  "build": "",
  "mode": "",
  "why": ""
}
