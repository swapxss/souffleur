# Verification

Each layer can be checked on its own. Nothing here depends on trusting the docs: every step names
the file or command that shows the result.

## The package is what it claims

```sh
souffleur version                     # souffleur <version>+<commit>
cat "$CLAUDE_PLUGIN_ROOT/dist/BUILD"  # the same string, from the plugin
shasum -a 256 build/souffleur-*.zip   # equals .source.sha256 in marketplace.json
```

The build string names the newest commit that touched the Go code, not `HEAD`, so a release commit
that only rewrites versions and hashes does not change it.

Rebuild from a clean checkout with the Go version in `scripts/go-version`: the zip must come out
byte-identical. `sh scripts/test-release.sh` checks the release script's bookkeeping with stand-in
build and package steps; the release workflow checks the real bytes.

## The mod swaps the body

1. Put one distinctive line in `prompt.md`, e.g. `MARKER-ONE`.
2. Start a terminal session, ask it to repeat the first paragraph of its system prompt.
3. `cat ~/.claude/souffleur/state/compose/<session>.json` must show `"swapped": true`,
   `"why": "ok"`, a `dropped` list containing the body ids, and `layout` either `full` or `lean`.

Then empty `prompt.md` (or leave only whitespace) and start another session: `"swapped"` becomes
false, `why` becomes `blank-prompt`, and `sections` still holds the built-in body. That is the
designed "nothing to say" state. (The Desktop block is different: an empty `append.md` there
removes the block rather than leaving it.)

## The shim rewrites the Desktop prompt

1. `~/.claude/souffleur/log/shim.jsonl` after a Desktop session should contain a record with
   `"mode": "rewrite"`, `"why": "ok"`.
2. `originals/latest.md` holds the appended prompt as it was before the rewrite.
3. The same session's `state/sessions/<session>.json` shows `surface: desktop`,
   `marker.state: ours`, `marker.mode: rewrite`, and `action` either `installed`, `upgraded` or
   `none`.

Passthrough is equally legible: `touch off`, start a session, and the new record says
`"mode": "passthrough", "why": "off"`. Remove the file again.

For a session that was never in rewrite mode, the reasons are `not-stream`, `no-config`, `off` and
`schema` — in that order of checks.

## Nothing was broken by the install

```sh
souffleur status   # target state, record, layout, newest reports
souffleur doctor   # exit 0 means no problem found
```

`doctor` checks the lock files, leftover staging, the bundle and `claude.real` signatures, that
every `resign` install has its backup, the SSH preimage hash, and each backup against its manifest.

Then uninstall and compare: after `souffleur uninstall`, `doctor` must be clean, the CLI must be
the original again, and — on macOS with a `resign` layout — the bundle must be byte for byte what
it was. Compare a known good copy of the CLI with `cmp`, not by eye.

## The hook is silent

Run it by hand:

```sh
printf '{"session_id":"check","source":"startup"}' | souffleur hook; echo "exit=$?"
```

Expected: exit 0, no output at all. Then look for `state/sessions/check.json`.

## The release is reproducible

```sh
sh scripts/build.sh && sh scripts/package.sh
sh scripts/build.sh && sh scripts/package.sh   # same sha256 both times
```

A difference means the toolchain or the source changed between runs; `SOUFFLEUR_RELEASE=1` makes a
differing Go version fatal instead of a warning.
