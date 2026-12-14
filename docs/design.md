# Design

This is the contract. Several comments in the Go code and in the shell scripts point here by
section name; those names are the headings below, so renaming one breaks the pointers.

The one-sentence version: a Claude Code plugin whose mod rewrites the composed system prompt, plus
a Go binary that rewrites what the Desktop app appends, installs itself there, and can put
everything back.

## Parts

One binary, three roles. The role is decided by the environment and by the executable's base name,
never by its arguments — args belong to the program the shim stands in for.

* `SOUFFLEUR_FILTER=1` → the stdin filter. It never returns; it does one job and exits.
* Base name `souffleur` → the manager: `hook`, `install`, `uninstall`, `status`, `doctor`,
  `version`, `help`.
* Any other base name → the shim, provided a regular file `<self>.real` or `<dir>/claude.real`
  exists and is not the same file (`os.SameFile`, so a symlink chain cannot make it exec itself).
  Without that neighbour it prints one line to stderr and exits 127 — deliberately not falling
  through to the manager, because the Desktop app passes its own arguments and `claude doctor`
  must never run `souffleur doctor`.

The plugin ships four things: `hooks/hooks.json` (the manifest), `hooks/register.ts` (the mod),
`launch.sh` (the SessionStart command) and `dist/` (four binaries plus the build string).

Two invariants hold everywhere: the hook must print nothing, and the config directory is the only
place state is read from, except for the record and lock that must live beside an installed target.

## The mod

`register.ts` runs inside Claude Code. It registers `prompt.compose`, `tool.call` for WebSearch,
`session.start` and `command.run` for the `/souffleur` command.

At compose time it receives the section list Claude Code built. Section ids without a `:` are the
engine's own; ids with one belong to some plugin. The body ids are `lean_body`, `intro`, `system`,
`doing_tasks`, `actions`, `tools`, `tone`. `layoutOf` reports `lean` when `lean_body` is present,
`full` when `intro` is, and `unknown` otherwise — layouts differ between Claude Code versions and
between compact and full prompts.

`swapBody` removes the body ids and every id listed in `drop-sections`, removes any earlier
`souffleur:body`, then inserts one section `{id: "souffleur:body", text: <prompt.md>, scope:
"session"}` after all shared sections and before the remaining non-shared ones. That position
matters: the engine drops a hook-installed section it finds in the wrong place. Other plugins'
sections are kept.

`decide` answers why a session was or was not changed: `no-config-dir`, `off`, `teammate`,
`headless`, `no-prompt`, `blank-prompt`, `unreadable-prompt`, or `ok`. The kinds come from
`sessionKind`: a teammate trait makes it `teammate`; at least one attached surface makes it `swap`
— terminal, background sessions, VS Code and most Desktop sessions report where they draw. Without
surfaces it is `headless`, which covers `-p` and Agent SDK runs (they bring their own prompt), a
`claude -p` started inside a Desktop session (`CLAUDECODE` set), and a CLI the hook reports as
`surface: other`, which cannot be told apart from those two.

Each compose writes `state/compose/<session>.json`: `v`, `at`, `entrypoint`, `surfaces`, `traits`,
`model`, `sections`, `dropped`, `pluginSections`, `layout`, `swapped`, `why`. Pruned to 200 on
`session.start`. This is the record to read when asking "did it swap, and why not".

For WebSearch the mod prepends a trimmed `websearch.md` and a blank line to every query, once —
calling it again with the same text is a no-op. Off or empty means untouched.

## The shim

The shim is the same binary copied into the CLI's place. Beside it, the original CLI is kept as
`<self>.real` or, in the macOS layout, as a re-signed `claude.real` inside the bundle.

On start it removes `SOUFFLEUR_FILTER` and `SOUFFLEUR_FILTER_RECORD` from its own environment so
they cannot reach the CLI, and resolves the effective arguments — including
`--args-from-env`, where the real argv arrives as a JSON list in `CLAUDE_CODE_ARGS_FROM_ENV`;
malformed JSON means passthrough with `why=args-env-unparsed`.

Then, in order, it passes through when: the arguments carry no `--input-format stream-json`
(`not-stream`); the config directory does not exist (`no-config`, and the shim never creates it);
`off` exists (`off`); `schema` is unreadable or above this build (`schema`). Passthrough writes the
marker, appends one line to `log/shim.jsonl`, and `exec`s the real CLI with argv[0] set to its
path. A failed exec prints one line and exits 127.

Otherwise it rewrites. It locks the OS thread (Linux `Pdeathsig` follows the forking thread), sets
`CLAUDE_CODE_ENABLE_APPEND_SUBAGENT_PROMPT=1` when `subagent-append.md` is non-blank and the
variable is unset, writes the marker, and creates a pipe. The filter is this same binary started
with `SOUFFLEUR_FILTER=1`, its stdin the session's, its stdout the pipe; it is released so the CLI
adopts it, its read end is `dup2`'d onto fd 0, and the shim execs the real CLI. The CLI keeps the
shim's pid, so Desktop's signals and the exit status belong to it.

The filter ends on the first of three events: stdin closes, a write to the pipe fails because the
CLI is gone, or the parent dies (Linux: `Pdeathsig` with a catchable signal, so the record is still
written; macOS: `getppid` polled every 250 ms). It forwards line by line and parses only lines
mentioning one of the triggers: `appendSystemPrompt`, `append_system_prompt`, `sdkMcpServers`,
`sdk_mcp_servers`, `mcp_set_servers`, `"initialize"`, `"claim_session"`.

It rewrites only `control_request` objects:

| Subtype | Fields it may set |
| --- | --- |
| `initialize` | `appendSystemPrompt`, `appendSubagentSystemPrompt`, `sdkMcpServers`, `sdkMcpServerConfigs`, `sdkMcpServerManifests` |
| `claim_session` | `append_system_prompt`, `sdk_mcp_servers` |
| `mcp_set_servers` | `servers` |

`off` and `schema` are re-read before each rewrite, because a prewarmed CLI may be minutes old.

For the main prompt: the original text is saved to `originals/<sha12>.md` and `originals/latest.md`
first. If `append.md` exists, its text replaces the field; two sections of the original are carried
over verbatim afterwards — lines from `## The user forked this session` or `## You are a session
started from another session` up to the next `#` or `<` — joined with two blank lines. A blank
`append.md` with nothing to carry deletes the field instead. No `append.md` at all means
passthrough. `subagent-append.md` goes into `appendSubagentSystemPrompt` when non-blank.

`drop-servers` is applied to the server lists: one name per line, `#` comments, names folded to
lowercase with non-alphanumerics replaced by `_`, matching entries removed. Anything that fails to
parse or serialise is forwarded byte for byte, so a rewrite can never corrupt a session.

`log/shim.log` holds `RFC3339 [pid] message` lines; `log/shim.jsonl` holds one record per start and
per end. Both rotate at 1 MiB to `.1` under a `flock` on `log/.lock`, waiting at most 500 ms; if
the lock is not free the line is still appended and rotation is skipped. `originals/` keeps the 50
newest distinct prompts; `latest.md` is never pruned.

## The hook

The hook is an installer with a time budget, not a prompt printer. It runs at SessionStart, looks
at which CLI it belongs to, and decides whether that CLI needs something done to it.

1. `launch.sh` runs `<binary> hook` with the hook JSON on stdin. It has already sent its own stdout
   and stderr to `/dev/null` and it exits 0 whatever the binary says.
2. The binary does the same silencing itself — fd 1 and 2 `dup2`'d to `/dev/null` — so a panic or a
   stray print cannot become model context.
3. It reads `{session_id, source}` from stdin: 1 MiB cap, 2 second timeout, a malformed or late
   input is not fatal.
4. It sets a 25 second deadline. Claude Code kills a SessionStart hook at 30; a rollback gets 4
   seconds of grace past the deadline.
5. It finds the CLI: walk up from the hook's parent, skipping shells (`sh`, `bash`, `zsh`, `dash`,
   `fish`, `env`, `busybox`) to depth 64, through `/proc/pid/stat` and `exe` on Linux and
   `/bin/ps -ww` on macOS with a 2 second timeout.
6. It classifies the marker the CLI carries — `none`, `inherited`, `unknown-protocol`,
   `newer-schema` or `ours` (see "The marker").
7. It maps the CLI's path to a target. A Desktop version directory is an install target, an SSH
   CLI file is report-only, anything else is `surface: other` with `action: none`, and a target
   whose key is empty (a fixed-path copy with no version directory left) is an error.
8. For a Desktop target the order is: `uninstall` file → restore; `off` → `action: off`; a marker
   of another protocol or a newer schema → leave it alone and report the error; an unreadable
   `schema` above 1 → the same; our marker with our build → nothing to do; installed with someone
   else's marker → `spare` (a prewarmed CLI, not ours to replace); our marker from another build →
   `upgrade`, subject to the version rules; no `consent` → `no-consent`; otherwise a fresh install.
9. Install, upgrade and uninstall run under the target's lock with the deadline in force. Each
   attempt is recorded in `state/heal/<key>.json`: three failures in a row at the same step, with
   the same CLI size and the same build, start a back-off; `ErrBusy` is not a failure, and a new
   build or a different CLI size resets the count.
10. Two fresh installs inside seven days means the third is refused (`gave-up`) until the heal
    state is cleared or consent is recorded again; adopted installs are exempt. An uninstall, by
    hand or through the `uninstall` file, clears the heal state.

Afterwards `state/sessions` and `state/compose` are pruned to 200 entries each — the current
session is never pruned — and, for Desktop targets, `state/originals` is pruned of backups whose
version directory is gone.

## The report

One JSON file per session, `state/sessions/<session_id>.json`, written through a temporary file
and a rename. Fields: `v`, `at`, `build`, `source`, `surface`, `cli`, `key`,
`marker{present,state,valid,v,schema,pid,build,mode,why,sameDir}`, `action`, `step`, `error`, `ms`.

`action` is one of `none`, `off`, `no-consent`, `spare`, `installing`, `installed`, `upgraded`,
`uninstalled`, `busy`, `gave-up`, `failed`. `step` names where an install got to, so a hook killed
by the timeout is still explainable. `error` and output tails are clipped to 4 KiB.

The session id must match `[A-Za-z0-9_-]{1,128}` and heal keys `[A-Za-z0-9][A-Za-z0-9._-]*`;
anything else would be a path traversal. A provisional report with `action: installing` is written
before every install, replacing the previous one for the session.

## The marker

The shim exports one variable, `SOUFFLEUR_SHIM`, so the hook and the mod can tell that the CLI they
are looking at is one of ours. Format: `v=1;build=…;mode=…;why=…;pid=…;schema=…;dir=…`, printable
ASCII only, at most 256 bytes, build truncated to 64 characters. The name must not contain `TOKEN`
or `KEY`: Claude Code scrubs such variables from subprocess environments.

`mode` is `rewrite` or `passthrough`, `why` names the reason, `pid` is the CLI's pid — always equal
to the shim's, because the shim always `exec`s — and `dir` is the first 12 hex digits of the sha256
of the config directory, so a hook reading a different `SOUFFLEUR_DIR` notices.

States: `none` (no marker), `inherited` (unparsable, or a pid that is not the CLI's, i.e. left over
from something else), `unknown-protocol` (`v` ≠ 1), `newer-schema`, `ours`. Neither unknown
protocol nor newer schema is ever written over: an older tool and a newer tool must not fight.

## Config directory

`$SOUFFLEUR_DIR` when it is absolute after expanding a leading `~/` against `$HOME`; otherwise
`$HOME/.claude/souffleur`, with `$HOME` falling back to the account database. A relative value, a
bare `~` or `./x` is ignored: the hook's working directory is the user's project.

Files: `prompt.md`, `append.md`, `subagent-append.md`, `drop-servers`, `drop-sections`,
`websearch.md`, `off`, `consent`, `uninstall`, `schema`; the binary also writes `bin/`,
`originals/`, `log/`, `state/`.

Every read goes through one function: `O_NONBLOCK` open, regular files only, at most 4 MiB, leading
UTF-8 BOM dropped; anything else reads as missing. This is what makes a FIFO in the config
directory harmless. `schema` missing, empty or whitespace reads as 1; a regular file that is not
one integer reads as unreadable, and the caller treats that as an error rather than a default.

## Install, upgrade, uninstall

A target is one place a CLI lives: a Desktop version directory on macOS
(`~/Library/Application Support/Claude/claude-code/<version>/<hash>`, key `<version>-<hash>`) or
one SSH CLI file on Linux (`~/.claude/remote/ccd-cli/<name>`, key = file name).

The record `.souffleur.json` sits at the target's root (`<root>/.souffleur.json`, or
`<file>.souffleur.json`) and holds `v`, `build`, `layout`, `installedAt`, `original.sha256` and
`backup`. It is written as `<path>.staged` and renamed. The lock is `<root>/.souffleur.lock` or
`<file>.souffleur.lock` — beside the target, not in the config directory, so two sessions with
different `SOUFFLEUR_DIR` still serialise. It is `flock`-polled every 25 ms for up to 5 s (cut by
the deadline), holds `pid since`, and is removed before unlocking with an identity re-check to
avoid the unlink race. Waiting too long is `ErrBusy`, which the hook reports as `busy`.

The macOS flow, in order: `recover` (drop a stale record, restore a verified backup, or remove a
leftover `claude.real`), `check` (the original is a regular Mach-O over 50 MB, no `.real` yet, and
a real team identifier unless signature checking is off), `backup` (clone `claude.app` into
`state/originals/<key>.partial` with a `manifest.json` of every path's type, mode, size, sha256 and
symlink target, verified by `diffTree`, then renamed), `entitlements` (read from the original),
`stage-real` (clone the CLI, ad-hoc sign it with those entitlements as `claude.real`),
`stage-shim` (copy ourselves, ad-hoc sign), `preflight` (run the staged shim with `--version`, 10 s,
output must look like a version), `swap` (rename `claude.real` into place, then the shim over
`claude`), `seal` (`codesign` the bundle and verify with `--deep --strict`), `record`.

Staging happens in a directory beside `claude.app`, never inside it: an unsigned file inside a
notarised bundle makes macOS call the app damaged. Nothing in the bundle changes until `swap`.
Any failure after `check` rolls back: remove record and staging, restore the tree from the backup
(changed files cloned through a temporary name, unlisted paths removed, manifest re-verified), drop
the backup only after that succeeds.

Upgrade reuses the existing `claude.real`, replaces only the shim, and refuses to run when the
installed version is newer, when the versions are equal but the commits differ, or when `dev`
meets anything. Uninstall restores the backup byte for byte when there is one, otherwise moves
`claude.real` back and re-seals; the record is removed and the backup dropped last. Without a
backup the CLI is ad hoc signed with the original entitlements, not byte-identical, and the output
says so. `consent` is left in place, so the printed note is that the next session will reinstall.

Linux has no byte backup: the layout is a rename. `stage-real` copies the CLI to `<file>.real`
through a staged name, hashing before and after; `stage-shim` writes `<file>.staged`, preflight
hard-links the real CLI in and runs `--version`; `swap` renames the staged file over the CLI.
Uninstall moves `.real` back and checks its sha256 against the record, refusing on a mismatch.

Tools are called by absolute path (`/usr/bin/codesign`, `/bin/cp`) with a 2 minute budget, 10 s for
preflight and 4 s of grace for a rollback after the deadline. `install.Main` writes one line per run
to `state/installs.jsonl` with `O_APPEND`; failing to log is a warning only.

## Installed

`inspect()` classifies a target rather than trusting a file:

* `clean` — nothing of ours.
* `installed` — a readable record, the real CLI, and a CLI of the shim's size.
* `adopted` — the real CLI and a shim-sized CLI, no readable record: installed by an earlier tool.
* `putBack` — an original-sized CLI (over 50 MB) with a record or a `.real`, i.e. ours left over
  after a restore that did not finish its bookkeeping.
* `broken` — a shim-sized CLI without its real CLI, or a record and `.real` without the CLI.

The dubious middle states are the ones `doctor` exists for; none of them is silently adopted or
silently deleted.

## macOS layout

Desktop keeps one copied CLI per version and hash under
`~/Library/Application Support/Claude/claude-code/`, and version 19.9903.1 also makes fixed-path
copies under `claude-code-fixed/<a|b>/claude.app/…`. Those are mapped back to the version directory
they were copied from by matching `Info.plist`, size and the last 8 MB (`sameProgram`), and a copy
that no longer matches any version directory cannot be installed into at all.

The bundle is re-signed as a whole because replacing one Mach-O inside it invalidates the
signature; the entitlements come from the original binary, and the seal is verified before the
record is written. If macOS refuses with `EPERM`, the install output points at App Management in
System Settings, which is what the user has to change.

Old backups under `state/originals/<key>` are pruned only when the key names no version directory
any more and no record points at that backup.

## Linux layout

`~/.claude/remote/ccd-cli/<name>` is a single file per remote CLI. The layout is `rename`: the
original becomes `<name>.real`, the shim takes the name, and `original.sha256` in the record is the
only proof of what was there. Nothing is signature checked and nothing is backed up, so an uninstall
after a lost `.real` fails loudly instead of guessing.
