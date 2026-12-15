# souffleur

English | [中文](README.zh.md)

Give Claude Code a system prompt you wrote yourself.

The tool replaces the main body of Claude Code's system prompt — the sections that open with
who you are, what you are doing, how you work and how you talk — with text from a file. It does
that in the terminal, in VS Code, in the Desktop app on macOS, and in sessions on Linux hosts you
reach over SSH. Everything else about the session, including the tools, the safety text and the
project instructions, stays as Claude Code sent it.

Written in Go, no third-party modules, one binary that ships inside a Claude Code plugin.

## Requirements

* macOS or Linux, `arm64` or `amd64`. Windows is not supported: the plugin's hook is a POSIX
  shell script and the Go side uses `flock`, `exec` and `dup2`.
* Claude Code 2.1.332 or newer (the mod API it uses). The Desktop install needs 2.1.345 for the
  `/souffleur` command to clear state on its own.
* For building from source: Go 1.27.5, exactly (see `scripts/go-version`).

## Install

```
/plugin marketplace add swapxss/souffleur
/plugin install souffleur@souffleur
```

Then write your prompt:

```sh
mkdir -p ~/.claude/souffleur
$EDITOR ~/.claude/souffleur/prompt.md
```

Start a new session. From then on every session's system prompt carries your text in place of the
built-in body. If `prompt.md` is missing, blank or unreadable, nothing is swapped and Claude Code
behaves as it did before — there is no half state.

## What the files in the config directory do

The config directory is `~/.claude/souffleur`, or `$SOUFFLEUR_DIR` when that holds an absolute
path (a leading `~/` is expanded against `$HOME`; a relative value is ignored on purpose, because
the hook runs inside your project directory).

| File | Effect |
| --- | --- |
| `prompt.md` | Your text replaces the composed body sections. This is the file that matters for the terminal, VS Code and headless sessions. |
| `append.md` | Replaces the block the Desktop app appends to the prompt (the `appendSystemPrompt` / `append_system_prompt` control messages). Two fork-related sections from the original are carried over verbatim. |
| `subagent-append.md` | Text appended to subagents' prompts (sets `appendSubagentSystemPrompt`). |
| `drop-sections` | One engine section id per line, `#` starts a comment. Those sections are dropped from the composed prompt. |
| `drop-servers` | One MCP server name per line, `#` starts a comment. The shim removes them from the server lists it forwards. |
| `websearch.md` | Text prepended, with a blank line, to every WebSearch query. |
| `off` | Exists: the mod and the shim both do nothing. |
| `consent` | Exists: the SessionStart hook may install the shim into Desktop's CLI. |
| `uninstall` | Exists: the hook puts Desktop's CLI back and deletes this file once nothing of ours is left. |
| `schema` | Config schema number. Empty or missing means 1. This build understands 1. |

`prompt.md` accepts any text, Markdown included, up to 4 MiB. Reads never block: a FIFO, a device,
a directory or anything over the limit counts as missing.

## Switches

Inside a session:

```
/souffleur status
/souffleur off
/souffleur on
/souffleur desktop on
/souffleur desktop off
```

`off` and `on` create and delete the `off` file. `desktop on` records consent and clears the
install back-off; `desktop off` asks for an uninstall at the next session start. The same switches
are files, so you can also `touch ~/.claude/souffleur/off`.

## The Desktop app

Desktop ignores the composed prompt: it sends its own prompt to the CLI as a control message after
the process has started. That is why souffleur puts a small shim where Desktop's CLI lives. The
shim looks at the CLI it is about to start and, when the session is a real interactive one, sits
between Desktop and the CLI, rewriting the control messages in flight.

* The shim is installed by the plugin's SessionStart hook, once `consent` exists. The hook has 25
  seconds before Claude Code kills it at 30; an install that cannot finish rolls back.
* The original CLI is kept as `claude.real` beside the shim, and the whole `claude.app` bundle is
  backed up byte for byte on macOS before it is touched.
* Installs are recorded in `.souffleur.json` next to the target; a lock beside it keeps two
  sessions from installing at once.
* Upgrades never downgrade. A build with the same version but another commit is not replaced
  automatically. Repeated failures at the same step back off, and two fresh installs inside seven
  days make the third wait until you clear the heal state or record consent again.

The manager commands, all on the same binary:

```
souffleur install [path]     install into every CLI found, or only into path
souffleur uninstall [path]   restore every installed CLI, or only path
souffleur status             what is installed where, plus the newest session reports
souffleur doctor             signatures, hashes, staged leftovers, locks; exit 1 on a problem
souffleur version
```

For a Linux host you reach over SSH, install by hand: copy the binary for that platform, then
`souffleur install` (the CLI lives at `~/.claude/remote/ccd-cli/<name>`, and the layout is a plain
rename, not a re-sign).

## What it does not do

* It does not touch the Claude Code application except the CLI file Desktop runs, and only after
  a verified backup; `uninstall` puts the backup back.
* It sends nothing anywhere. There is no network code in the binary; the plugin declares no
  network hosts.
* It does not decide what your prompt says. A missing, blank or unreadable `prompt.md` changes
  nothing at all; only the Desktop appended block treats blank as "remove this".
* It does not keep the old prompt away from you: every replacement leaves the original in
  `originals/latest.md` (and the last 50 distinct ones as `<sha12>.md`).

## Repository layout

| Path | Contents |
| --- | --- |
| `cmd/souffleur` | `main`, which picks the role: filter, shim or manager |
| `internal/shim` | the shim, the stdin filter and the stream-json rewrites |
| `internal/hook` | the SessionStart hook: find the CLI, decide, install, report |
| `internal/install` | install, upgrade and uninstall for the macOS and SSH layouts |
| `internal/config`, `internal/marker` | config directory and the marker environment variable |
| `plugin` | what the marketplace ships: `hooks.json`, `register.ts`, `launch.sh`, `dist/` |
| `scripts` | build, package, release and their tests |
| `docs` | design notes, behaviour, surfaces, troubleshooting, verification |

`docs/design.md` is the contract the code comments point at. `docs/how-it-works.md` follows one
session from start to prompt. `docs/prompts/` holds captured copies of the prompt text Claude Code
ships with, kept as reference for the section ids the mod swaps.

## Build from source

```sh
sh scripts/build.sh      # four binaries into plugin/dist, plus the build string
sh scripts/package.sh    # build/souffleur-<version>.zip and its sha256
```

`scripts/build.sh` refuses to produce a release with any Go other than the version in
`scripts/go-version`, builds with `-trimpath -buildvcs=false -buildid=` and stamps
`<version>+<7 hex of the newest commit that touched the Go code>`, so the same source produces the
same bytes. `scripts/release.sh <version>` builds a zip in a clean worktree and writes its sha256
into `.claude-plugin/marketplace.json`; the release workflow rebuilds the zip from the tag and
refuses to publish unless the hashes match.

`sh scripts/test-launch.sh`, `sh scripts/test-manifest.sh` (needs `jq`) and
`sh scripts/test-release.sh` test the shell side; `go test -race ./...` the Go side.

## License

MIT. See `LICENSE`.
