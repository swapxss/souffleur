# Where it works, and what changes on each surface

| Surface | Prompt body | Appended prompt | Mechanism |
| --- | --- | --- | --- |
| Terminal (`claude`) | `prompt.md` | — | the mod, at compose time |
| VS Code extension | `prompt.md` | — | the mod, at compose time |
| Desktop app, interactive (macOS) | `prompt.md` | `append.md` | the mod plus the shim |
| Desktop app, headless session | untouched | untouched | recognised and left alone |
| `-p` run or Agent SDK session | untouched | untouched | recognised and left alone |
| Teammate session | untouched | untouched | recognised and left alone |
| SSH CLI (`~/.claude/remote/ccd-cli/<name>`) | `prompt.md` | `append.md` | the mod plus the shim, installed by hand |

The mod is what makes `prompt.md` work anywhere, because every surface composes a prompt. The shim
is only needed where the app appends text to the prompt after the process has started, which today
is the Desktop app on macOS.

## How a surface is recognised

Every compose input lists the surfaces attached to the session. One or more of them means an
ordinary `swap` — that is how the terminal, background sessions, VS Code and most Desktop sessions
are recognised.

Without any, the entrypoint decides. Anything other than `claude-desktop` is a `-p` or Agent SDK
run: those bring their own system prompt and are left alone. For `claude-desktop`, `CLAUDECODE`
in the environment marks a `claude -p` started inside a Desktop session's Bash tool, and without it
the hook's report decides, where `surface: other` means the CLI is not the Desktop app's and
`surface: desktop` means it is.

Leaving those sessions alone is the point: a headless run composes its own prompt, and swapping the
body there would fight the caller's instructions.

## Desktop on macOS

Desktop keeps a copy of the CLI per version and hash, and sometimes fixed-path copies of it, and
re-signs the whole bundle. souffleur therefore replaces the CLI file, backs up the bundle byte for
byte first, and re-signs the bundle before recording the install. The manager refuses to touch a
fixed-path copy that no longer matches any version directory: it cannot be restored afterwards.

Because the app updates by installing a new version directory, an update silently leaves the shim
behind on the old one. The next session start sees an installed target of another build and
upgrades it, provided it is newer, or installs into the new directory when the old one is gone.

## SSH hosts on Linux

The remote CLI is a single file under `~/.claude/remote/ccd-cli/`, unsigned, with no bundle and no
backup. The layout is a rename: the original becomes `<name>.real` and the record holds its sha256.
Install it by hand — copy the binary for the host's platform and run `souffleur install` there.
Uninstalling checks the hash before putting the file back, and fails instead of guessing if it no
longer matches.

## What is not covered

* Windows. The hook is POSIX `sh`, and the shim uses `flock`, `exec` and `dup2`.
* Sandboxed or read-only installs of the Desktop app (a CLI inside a signed, sealed location that
  cannot be rewritten, or one the user cannot modify). The install reports the failure and rolls
  back; macOS App Management in System Settings is the usual remedy.
* A Desktop build that did not exist when you installed: the binary for that architecture has to
  exist in `plugin/dist/`, so an `arm64`-only machine and an `amd64`-only machine need the two
  binaries the package ships.
