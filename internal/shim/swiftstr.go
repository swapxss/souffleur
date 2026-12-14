package shim

// The first version of the shim was written in Swift, whose String works in Characters (extended
// grapheme clusters) and whose Foundation has its own character sets. It leaned on that in a few
// places; config files people already have, and the log lines they read, were written against it.
// These helpers reproduce what those exact calls do, as measured with swiftc on macOS 27:
//
//   line.hasPrefix("#")                  "#" + U+FE0F U+20E3 is the keycap emoji, not "#"  → hasPrefixChar
//   raw.split(separator: "#", ...)       same: only a "#" that is a Character of its own  → beforeHash
//   s.prefix(while: { $0 != "\n" })      "\r\n" is one Character, so only a bare LF stops → firstLine
//   text.split(whereSeparator: \.isNewline)                                                 → isNewline
//   trimmingCharacters(in: .whitespaces)  Zs + tab                                          → trimBlanks
//   trimmingCharacters(in: .whitespacesAndNewlines) is White_Space = strings.TrimSpace
//   name.lowercased()                     full mapping: U+0130 → "i" U+0307                → lowercased
//   CharacterSet.alphanumerics            L*, M*, N*                                       → isAlphanumeric
//   "\([String])" in a log line           ["a", "b"] with debugDescription escapes        → swiftList
//   components(separatedBy: "\n")         splits per scalar on Darwin (CR stays)          = strings.Split
//
// Swift on Linux (Foundation 6.1) differs from Darwin in three of these: it keeps a leading BOM,
// does not split "\r\n" on "\n", and an atomic write does not keep an existing file's permissions.
// This port does what Darwin does, on every platform.
//
// Not reproduced: Swift compares strings up to canonical equivalence ("e\u0301" == "\u00e9"), which
// only matters for decomposed server names in drop-servers and for the order of names in a
// "dropped" log line.

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const bom = "\uFEFF"

// joins reports whether r attaches to the character before it, making one Swift Character:
// Grapheme_Cluster_Break Extend / SpacingMark / ZWJ, i.e. marks, variation selectors, ZWNJ,
// emoji modifiers, tags.
func joins(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc, unicode.Other_Grapheme_Extend) ||
		r == 0x200D || (r >= 0x1F3FB && r <= 0x1F3FF) || r == 0x0E33 || r == 0x0EB3
}

// hasPrefixChar is String.hasPrefix for an ASCII prefix: the bytes match and what follows does
// not fuse with the prefix's last character.
func hasPrefixChar(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[len(prefix):])
	return !joins(r)
}

// beforeHash is everything before the first "#" Character.
func beforeHash(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '#' {
			if r, _ := utf8.DecodeRuneInString(s[i+1:]); !joins(r) {
				return s[:i]
			}
		}
	}
	return s
}

// firstLine is s.prefix(while: { $0 != "\n" }).
func firstLine(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			return s[:i]
		}
	}
	return s
}

// isNewline is Character.isNewline per scalar ("\r\n" splits on both, the empty piece is dropped).
func isNewline(r rune) bool {
	return (r >= '\n' && r <= '\r') || r == 0x85 || r == 0x2028 || r == 0x2029
}

func trimBlanks(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == '\t' || unicode.Is(unicode.Zs, r) })
}

func lowercased(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "\u0130", "i\u0307"))
}

func isAlphanumeric(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r)
}

// swiftList renders a [String] the way string interpolation does.
func swiftList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = swiftQuote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// swiftQuote is String.debugDescription: \\ \" \' \0 \n \r \t, other ASCII controls as \u{XX};
// a scalar that would fuse with the quote or with an escape just written is spelled out as
// \u{XXXX} (\u{XXXXXXXX} above the BMP). Everything else is written as is.
func swiftQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	afterEscape := true // the opening quote counts
	for _, r := range s {
		switch {
		case r == '\\' || r == '"' || r == '\'':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == 0:
			b.WriteString(`\0`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7F:
			fmt.Fprintf(&b, `\u{%02X}`, r)
		case afterEscape && joins(r) && r <= 0xFFFF:
			fmt.Fprintf(&b, `\u{%04X}`, r)
		case afterEscape && joins(r):
			fmt.Fprintf(&b, `\u{%08X}`, r)
		default:
			b.WriteRune(r)
			afterEscape = false
			continue
		}
		afterEscape = true
	}
	b.WriteByte('"')
	return b.String()
}
