# Examples

Two files, both optional, both plain text. Copy them into your config directory
(`~/.claude/souffleur/`) and edit them there.

```sh
mkdir -p ~/.claude/souffleur
cp examples/prompt.md ~/.claude/souffleur/prompt.md
cp examples/append.md ~/.claude/souffleur/append.md   # macOS Desktop only
```

* `prompt.md` — the body of the system prompt: who the model is, what it is doing, how it works and
  how it talks. This is the file that decides the replacement everywhere.
* `append.md` — the block the Desktop app appends after the process has started. Only Desktop uses
  it. Leaving it empty deletes that block; not having the file at all leaves it as Desktop sent it.

Both accept Markdown and any length up to 4 MiB. Neither is a template with holes to fill: what you
write is what the model reads, so write the prompt you actually want, in the second person, and
keep it short enough that you would re-read it.

The examples are deliberately plain. They show the shape — a role, a short list of how to work, a
list of how to talk — not a prompt worth keeping as is.
