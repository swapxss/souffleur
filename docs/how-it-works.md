# How a session actually goes

Three mechanisms can change a prompt, and which ones run depends on where the session lives. This
page follows the code; `docs/design.md` has the contracts and `docs/surfaces.md` the matrix.

## 1. Session start: the hook

Claude Code runs the plugin's SessionStart hook — `sh "${CLAUDE_PLUGIN_ROOT}/launch.sh"`, matcher
`startup|resume|clear|fork`. `launch.sh` sends its own stdout and stderr to `/dev/null`, picks
`dist/souffleur-<os>-<arch>`, copies it to a directory named after the build string (under
`$CLAUDE_PLUGIN_DATA`, else `<config>/bin/`), keeps the running build plus the newest other one,
and runs `<binary> hook` with the hook JSON on stdin. It exits 0 no matter what.

The binary does the same silencing one level lower: fd 1 and fd 2 are `dup2`'d to `/dev/null`
before any work. A SessionStart hook's stdout becomes model context, so a stray print would be a
bug with teeth.

It then finds the CLI by walking up its own process tree past shells, classifies the marker on that
process, and maps the CLI path to a surface:

* a Desktop CLI → an install target; the hook decides whether to install, upgrade, restore, or do
  nothing this time;
* an SSH CLI file → report only, never installed from inside a session;
* anything else (a terminal `claude`, an editor extension) → `action: none`.

It writes `state/sessions/<session>.json` either way. If Desktop is involved and consent exists but
the shim is not in place yet, the report's action is `installing` at the step it reached, so a
session that dies mid-install still explains itself.

In the terminal nothing is installed: there is no CLI to wrap. The prompt work happens in the mod.

## 2. Compose: the mod

Claude Code composes the system prompt from named sections and hands the result to the plugin's
`prompt.compose` handler. The handler:

1. drops the body sections — `lean_body`, `intro`, `system`, `doing_tasks`, `actions`, `tools`,
   `tone` — and every id listed in `drop-sections`;
2. drops any earlier `souffleur:body` (a resumed or forked session can arrive with one);
3. inserts `souffleur:body` with the text of `prompt.md`, after the shared sections and before the
   other non-shared ones, with `scope: "session"`.

Position and scope are both load-bearing: the engine discards a hook-installed section it finds in
the wrong place, and it treats the section as belonging to this session only, so nothing is cached
across sessions.

Everything else stays: the tool descriptions, the safety text, the environment block, the project
instructions, and sections other plugins added.

If the config directory is missing, `off` exists, the session is a teammate or headless one, or
`prompt.md` is missing, blank or unreadable, nothing is inserted and the reason goes into
`state/compose/<session>.json` as `why`. A blank `prompt.md` therefore keeps the built-in body:
there is a difference between "I have nothing to say" and "remove the body", and the mod only
implements the first. The shim is the other way round — a blank `append.md` there deletes the
Desktop block, because that block is entirely yours.

## 3. Desktop: the shim

The Desktop app does not use the composed prompt as the final word. It starts the CLI and then
sends control requests over a stream-json pipe, one of which carries the text it wants appended to
the system prompt.

That is what the shim exists for. It sits at the CLI's path, with the original beside it as
`claude.real`. On start it decides whether this process is worth rewriting:

| Check | Reason recorded | What happens |
| --- | --- | --- |
| `--input-format stream-json` missing | `not-stream` | exec the real CLI untouched |
| config directory missing | `no-config` | same |
| `off` exists | `off` | same |
| `schema` unreadable or above 1 | `schema` | same |
| otherwise | `ok` | rewrite mode |

In rewrite mode it starts itself as a filter with a pipe, hands fd 0 to the pipe, and execs the
real CLI. The CLI sees an ordinary stdin. The filter reads each line, and only touches lines that
mention a trigger — the append fields, the MCP server lists, `initialize`, `claim_session`. For the
main prompt it first saves the original to `originals/latest.md` (and `originals/<sha12>.md`), then:

* `append.md` non-blank → the field becomes that text; two fork-related sections from the original
  are carried over after it, because losing them changes how a forked session behaves;
* `append.md` blank → the field is deleted;
* no `append.md` → the line goes through unchanged.

`subagent-append.md` fills `appendSubagentSystemPrompt` when it is non-blank, and the shim tells
the CLI to honour that field through `CLAUDE_CODE_ENABLE_APPEND_SUBAGENT_PROMPT=1` — only when the
file has something in it, so an empty file changes nothing. `drop-servers` removes named MCP
servers from the lists in flight.

A line that does not parse, or that cannot be serialised again, is forwarded byte for byte. A
rewrite never turns a working session into a broken one; at worst it changes nothing.

The filter stops when the session's stdin closes, when the pipe breaks because the CLI is gone, or
when its parent dies. Then it writes its log record and exits, closing the pipe last — so the CLI
only sees EOF after the record exists.

## 4. Reading the result

For a session that ended up with the wrong prompt, the order to look in is: the compose record
(what the mod decided and which ids it dropped), the session report (what the hook did to Desktop),
`log/shim.jsonl` (whether the shim rewrote or passed through, and why), and `originals/latest.md`
(what the Desktop prompt was before the rewrite).

`/souffleur status` prints all four in one go, as does `souffleur status` from outside a session.

## 5. Precedence, in one place

Turned off beats everything: with `off` present neither the mod nor the shim acts, whatever else
is configured. For Desktop, `uninstall` beats `off` and `consent` — a pending uninstall completes
even if you switched the tool off in the meantime. Between the mod and the shim there is no
conflict: the mod decides the composed body, the shim decides the appended block, and they read
different files.

A marker or a config schema from a different protocol version is never overwritten. If it is newer
than this build understands, the session is left as it is and the report says so; upgrading the
plugin is the fix, not editing state by hand.
