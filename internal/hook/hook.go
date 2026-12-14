// Package hook is `souffleur hook`, run by the plugin's SessionStart command hook.
// docs/design.md, "The hook", is the contract.
package hook

import "io"

// Run reads the hook input from stdin and does its work. It writes nothing to stdout or
// stderr and never panics out; the caller exits 0.
func Run(stdin io.Reader) {}
