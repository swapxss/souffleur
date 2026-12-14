# Troubleshooting

Start with `/souffleur status` inside a session, or `souffleur status` from a shell, then
`souffleur doctor` if it mentions an install. Everything below assumes those two were read.

## The prompt did not change

`state/compose/<session>.json` has the answer in `why`:

| `why` | Meaning | Fix |
| --- | --- | --- |
| `no-config-dir` | the config directory does not exist | `mkdir -p ~/.claude/souffleur` |
| `off` | the `off` file exists | `/souffleur on` |
| `no-prompt` | `prompt.md` missing | write it |
| `blank-prompt` | `prompt.md` is whitespace only, so nothing is swapped | write something, or remove the file |
| `unreadable-prompt` | a directory, a FIFO, or over 4 MiB | replace it with a regular file |
| `headless` / `teammate` | this session kind is left alone | none; that is by design |
| `ok` | it swapped | look at `sections` and `dropped` to see what was removed |

If `why` is `ok` but the prompt still looks old, check `layout`: `unknown` means the build of
Claude Code does not have the body ids this version knows, and it is worth reporting with the
`layout`, `sections` and `dropped` fields attached.

## The Desktop app ignores it, or the prompt doubled

Desktop needs the shim. Check the last session report's `action` and `marker.state`:

* `no-consent` — `consent` is missing. `/souffleur desktop on`.
* `none` with `action: none` and `surface: other` — the hook did not find a Desktop CLI. That is
  what happens when the app is not running yet, or when its CLI lives somewhere the scan does not
  look.
* `spare` — the CLI was installed by something else (another tool, or an earlier build with its
  marker gone). Upgrade is refused; run `souffleur install` by hand.
* `busy` — another session was installing. Nothing to do; it retries next time.
* `gave-up` — two fresh installs inside seven days; the third is refused. Fix the cause, then clear
  `state/heal/` and `/souffleur desktop on` again.
* `unknown-protocol` or `newer-schema` — the shim or the config is from a different version. The
  hook never overwrites those; update the plugin.

A doubled prompt usually means both the mod and the shim applied text that says the same thing: the
body from `prompt.md`, and the appended block from `append.md`. `drop-sections` or an empty
`append.md` (which deletes the field) resolves it.

## `souffleur: the real Claude Code CLI is missing beside …`

The shim is in place but `claude.real` is gone, so it exits 127 instead of guessing. This is what a
Desktop update that deleted the version directory can leave behind. Either reinstall that Desktop
version or run `souffleur uninstall`; the message names the exact path.

## macOS says "Operation not permitted"

The install output names App Management. Grant the terminal or Desktop access to modify apps in
System Settings → Privacy & Security, then retry. The install has rolled back already; nothing is
half-done.

## `souffleur doctor` complains

| Problem | What it means |
| --- | --- |
| a lock held for over a minute | a previous install died without removing its lock; no process holds it, so removing the file is safe |
| staged leftovers (`*.staged`, `claude.staged/`) | a rollback did not finish; the next install removes them |
| bundle signature fails | the bundle was modified after sealing; re-run `souffleur install` or `uninstall` |
| `claude.real` signature fails | the kept original is damaged; a verified backup is the recovery path |
| backup missing for a `resign` install | the target cannot be restored byte for byte; uninstall will move the real CLI back instead and say so |
| a backup does not match its manifest | the backup changed on disk; it will not be used for a restore |
| SSH preimage hash mismatch | the `.real` file is not the one that was recorded; do not uninstall blindly |

## The hook seems to do nothing

It is supposed to print nothing — its stdout would become model context, so both the shell script
and the binary silence fd 1 and 2. Judge it by `state/sessions/` and by `souffleur status`, never
by hook output.

It also has a budget: 25 seconds, with 4 seconds of grace for a rollback, because Claude Code kills
a SessionStart hook at 30. On a slow disk a first install into a large bundle can hit that; the
report shows `error: out of time` at the step it reached, and the rollback puts the bundle back.

## Nothing at all happens and `status` shows no reports

Check, in order: the plugin is enabled and its SessionStart hook is registered
(`hooks/hooks.json` must have `SessionStart` inside the top-level `hooks` key — a top-level
`SessionStart` passes validation and is silently dropped); `launch.sh` is executable; the binary in
`plugin/dist/` matches `uname -s`/`uname -m`; `SOUFFLEUR_DIR`, if set, is absolute.

## Where the evidence is

```
<config>/log/shim.log            one line per shim start, passthrough or rewrite
<config>/log/shim.jsonl          the same as records, with the marker fields
<config>/originals/latest.md     the appended prompt before the last rewrite
<config>/state/sessions/*.json   what the hook did, per session
<config>/state/compose/*.json    what the mod composed, per session
<config>/state/heal/*.json       install failures and their back-off
<config>/state/installs.jsonl    one line per install, upgrade or uninstall
```

`state/compose` and `state/sessions` keep the newest 200. `log/` rotates at 1 MiB. If you are
reporting a bug, these files are the report; the prompt text itself is only in `originals/`.
