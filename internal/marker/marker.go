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
	Why    string // "ok", "off", "no-config", "schema", "not-stream", "args-env-unparsed", "spawn-failed"
	Pid    int
	Schema int
	Dir    string // first 12 hex digits of the sha256 of the shim's config directory
	Raw    string
}

// States a reader classifies a marker into (docs/design.md, "The marker").
const (
	StateNone            = "none"
	StateInherited       = "inherited"
	StateUnknownProtocol = "unknown-protocol"
	StateNewerSchema     = "newer-schema"
	StateOurs            = "ours"
)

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
		";schema=" + strconv.Itoa(m.Schema) +
		";dir=" + clean(m.Dir)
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
		case "dir":
			m.Dir = v
		}
	}
	return m, hasV
}

// ValidFor reports whether m was set by the shim that exec'd the CLI process cliPid.
// The shim always execs the real CLI, so its pid is the CLI's; an inherited marker
// carries another process's pid and fails this check.
func (m Marker) ValidFor(cliPid int) bool {
	return m.Pid > 0 && m.Pid == cliPid
}

// State classifies a raw marker value for the CLI process cliPid, given the highest
// config schema the reader understands.
func State(raw string, cliPid, schema int) (Marker, string) {
	if raw == "" {
		return Marker{}, StateNone
	}
	m, ok := Parse(raw)
	switch {
	case !ok || !m.ValidFor(cliPid):
		return m, StateInherited
	case m.V != Version:
		return m, StateUnknownProtocol
	case m.Schema > schema:
		return m, StateNewerSchema
	}
	return m, StateOurs
}
