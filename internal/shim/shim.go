// Package shim stands in for the Claude Code CLI inside the Desktop app.
// docs/design.md, "The shim", is the contract.
package shim

// FindReal decides the personality: ok is true when self should act as the shim for real.
func FindReal(self string) (real string, ok bool) { return "", false }

// Run is the shim. It does not return.
func Run(self, real string) { panic("not implemented") }
