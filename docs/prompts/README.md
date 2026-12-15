# Captured prompt text

The files here are copies of prompt text that Claude Code ships with, kept as data rather than as
documentation. They are not written for this project and they are not authoritative: when Claude
Code changes, they are stale until someone captures them again from the installed version.

They exist for two reasons:

1. The mod works by section id. These captures are how the body ids (`lean_body`, `intro`,
   `system`, `doing_tasks`, `actions`, `tools`, `tone`), the shared sections and the subagent
   prompts can be read side by side with what the engine actually composes.
2. A diff against a new capture is the fastest way to notice that a version moved a section,
   renamed one, or changed a layout. `state/compose/<session>.json` records the ids a live session
   really had; that record compared with these files is the useful signal.

* `server-safety-block.md` — the safety text around the server prompt.
* `subagents/` — the built-in subagent prompts: `Explore`, `Plan`, `claude`, `general-purpose`,
  `statusline-setup`.
* `websearch.md` — the WebSearch prompt, which is also what `websearch.md` in the config directory
  is prepended alongside.

To refresh them, capture the text from the version you care about and record that version in the
commit message. Do not edit the text to match this project: the value of these files is that they
are untouched copies.
