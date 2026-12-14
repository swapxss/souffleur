# Versions

This repository carries one line: `0.1.0`. The version lives in two files that must agree —
`plugin/.claude-plugin/plugin.json` (what the plugin reports) and `.claude-plugin/marketplace.json`
(what an installer reads) — and in the tag, `v<version>`.

A build is `<version>+<7 hex>`: the newest commit that touched `go.mod`, `go.sum`, `cmd` or
`internal`, with `-dirty` appended when that code is not committed. The string is compiled in, so
`souffleur version` and `dist/BUILD` must always show the same thing.

## 0.1.0

* One binary with three roles: the stdin filter, the Desktop CLI shim, the manager.
* The mod (`plugin/hooks/register.ts`) replaces the composed body sections with `prompt.md`, drops
  `drop-sections`, and prepends `websearch.md` to WebSearch queries.
* The shim replaces Desktop's appended prompt with `append.md`, carries the two fork sections over,
  sets `appendSubagentSystemPrompt` from `subagent-append.md`, and removes `drop-servers` names
  from the MCP server lists.
* Installs into Desktop (macOS, byte-for-byte bundle backup, re-sign, verify) and into SSH CLIs
  (Linux, rename layout, sha256 preimage), with rollback, locks, reports and a heal back-off.
* `hook`, `install`, `uninstall`, `status`, `doctor`, `version`; `/souffleur` with `status`, `on`,
  `off`, `desktop on`, `desktop off`.
* Release zip: the four binaries, `register.ts`, `hooks.json`, `launch.sh`, `BUILD`. Its sha256 is
  recorded in `marketplace.json`; the release workflow rebuilds it from the tag and refuses to
  publish unless the hashes match.

## Cutting a release

```sh
sh scripts/release.sh 0.1.1     # builds in a clean worktree, writes version, url and sha256
git add plugin/.claude-plugin/plugin.json .claude-plugin/marketplace.json
git commit -m "Release v0.1.1"
git tag v0.1.1
git push origin v0.1.1          # the workflow publishes the zip
git push origin main            # and only then the branch the marketplace lives on
```

The order is not cosmetic: installs read `marketplace.json` from the default branch, so pushing the
branch first would hand people a URL whose zip does not exist yet.
