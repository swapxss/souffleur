// Package marker reads and writes SOUFFLEUR_SHIM, the variable the shim puts in the
// environment of the real CLI. docs/design.md, "The marker", is the contract.
package marker

import (
	"strconv"
	"strings"
)

// Env is the variable's name. It must not contain words such as TOKEN or KEY, which
// CLAUDE_CODE_SUBPROCESS_ENV_SCRUB removes from hook environments.
const Env = "SOUFFLEUR_SHIM"

// Version is the protocol number this build writes and understands.
const Version = 1

// MaxLen is the longest value a writer may produce.
const MaxLen = 256

// Marker is one parsed value. Raw keeps the original string.
type Marker struct {
	V      int
	Build  string
	Mode   string // "rewrite" or "passthrough"
	Why    string // "ok", "off", "no-config", "schema", "not-stream", "spawn-failed"
	Pid    int
	Schema int
	Raw    string
}

// String formats m as key=value pairs joined by ";". Values are cut so the whole stays
// within MaxLen; characters other than printable ASCII, ";" and "=" become "_".
func (m Marker) String() string {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r < 0x21 || r > 0x7e || r == ';' || r == '=' {
				return '_'
			}
			return r
		}, s)
	}
	build := clean(m.Build)
	if len(build) > 64 {
		build = build[:64]
	}
	return "v=" + strconv.Itoa(m.V) +
		";build=" + build +
		";mode=" + clean(m.Mode) +
		";why=" + clean(m.Why) +
		";pid=" + strconv.Itoa(m.Pid) +
		";schema=" + strconv.Itoa(m.Schema)
}

// Parse reads a value. ok is false for an empty string, one longer than MaxLen, or one
// without a numeric v. Unknown keys are ignored; a malformed pid or schema reads as 0.
func Parse(s string) (m Marker, ok bool) {
	if s == "" || len(s) > MaxLen {
		return Marker{}, false
	}
	m.Raw = s
	hasV := false
	for _, kv := range strings.Split(s, ";") {
		k, v, found := strings.Cut(kv, "=")
		if !found {
			continue
		}
		switch k {
		case "v":
			if n, err := strconv.Atoi(v); err == nil {
				m.V, hasV = n, true
			}
		case "build":
			m.Build = v
		case "mode":
			m.Mode = v
		case "why":
			m.Why = v
		case "pid":
			m.Pid, _ = strconv.Atoi(v)
		case "schema":
			m.Schema, _ = strconv.Atoi(v)
		}
	}
	return m, hasV
}

// ValidFor reports whether m was set by a shim that exec'd the CLI process cliPid
// (same pid) or spawned it (the CLI's parent). An inherited marker fails this check.
func (m Marker) ValidFor(cliPid, cliPPid int) bool {
	return m.Pid > 0 && (m.Pid == cliPid || m.Pid == cliPPid)
}
