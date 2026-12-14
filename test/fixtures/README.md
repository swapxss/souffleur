# Test fixtures

Inputs and expected outputs for the shim tests. They are data files, not examples for users: the
examples of what you write live in `examples/` at the top of the repository.

* `config/` — a config directory as the shim sees one: `append.md`, `subagent-append.md` and
  `drop-servers`. A test points `SOUFFLEUR_DIR` here (or copies it into a temporary directory) and
  the shim reads these files exactly as it would read yours. Comparisons are byte for byte, so keep
  the files exactly as they are, trailing newline included.
* `frames/` — the input side: JSONL lines as they arrive on the CLI's stdin, one control request or
  one ordinary message per file.
* `golden/` — the expected output for the same frames: the rewritten JSONL, plus one log sample.

Rules for changing them:

1. A failure is a real difference first. Read the actual output before editing a golden file; if
   the shim changed on purpose, the golden changes in the same commit as the reason.
2. Never hand-edit a golden file to make a test pass. Regenerate it by running the test and reading
   the diff, so the bytes in git are bytes the code produced.
3. Both sides stay LF. A CRLF conversion changes every compared line and the failure looks nothing
   like its cause.

The Go tests in `internal/shim` and `internal/hook` read these paths relative to the package
directory, so moving a file here breaks them by path, not by content.
