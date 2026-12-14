package shim

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// Which field each message carries the prompt in, and where the MCP server lists are.
var (
	keyFor         = map[string]string{"initialize": "appendSystemPrompt", "claim_session": "append_system_prompt"}
	subagentKeyFor = map[string]string{"initialize": "appendSubagentSystemPrompt"}
	serverFields   = map[string][]string{
		"initialize":      {"sdkMcpServers", "sdkMcpServerConfigs", "sdkMcpServerManifests"},
		"claim_session":   {"sdk_mcp_servers"},
		"mcp_set_servers": {"servers"},
	}
)

// A line is parsed only if it contains one of these. Quoted "initialize" / "claim_session" can only
// be a whole JSON string (quotes inside strings are \"), and base64 has no quotes, so 5 MB image
// lines are never parsed, while an initialize that carries none of the fields is still recognised.
var triggers = [][]byte{
	[]byte("appendSystemPrompt"), []byte("append_system_prompt"), []byte("sdkMcpServers"),
	[]byte("sdk_mcp_servers"), []byte("mcp_set_servers"), []byte(`"initialize"`), []byte(`"claim_session"`),
}

// Sections of the original that belong to this one session (forked from / started by another
// session, with session ids and who to report to). append.md cannot know them, so they are carried
// over verbatim after it: from a line with one of these prefixes up to the next line starting with # or <.
var carryPrefixes = []string{"## The user forked this session", "## You are a session started from another session"}

// rewrite returns the bytes to forward instead of line, or nil to forward line unchanged.
func (s *shim) rewrite(line []byte) []byte {
	if !slices.ContainsFunc(triggers, func(t []byte) bool { return bytes.Contains(line, t) }) {
		return nil
	}
	obj, ok := parseObject(line)
	if !ok {
		return nil
	}
	if t, _ := obj["type"].(string); t != "control_request" {
		return nil
	}
	req, ok := obj["request"].(map[string]any)
	if !ok {
		return nil
	}
	sub, ok := req["subtype"].(string)
	if !ok {
		return nil
	}
	key, hasKey := keyFor[sub]
	subKey, hasSub := subagentKeyFor[sub]
	fields, hasFields := serverFields[sub]
	if !hasKey && !hasSub && !hasFields {
		return nil
	}
	// The filter may outlive the moment it was started by minutes (Desktop keeps a prewarmed CLI),
	// so off and schema are read again for every control request, as the mod reads them for
	// every compose. Either one means this line goes out as Desktop sent it.
	if why := s.passWhy(); why != "" {
		s.logLine(fmt.Sprintf("%s passthrough (%s)", sub, why))
		s.mu.Lock()
		s.rec.Passed = appendNew(s.rec.Passed, sub+":"+why)
		s.mu.Unlock()
		return nil
	}

	var notes []string
	d := delta{originals: map[string]string{}, dropped: map[string][]string{}}
	changed := false

	if _, present := req[key]; hasKey && present {
		d.present = append(d.present, sub+"."+key)
	}
	if original, isText := req[key].(string); hasKey && isText {
		sha := sha12(original)
		s.saveOriginal(original, sha, "")
		d.originals[sub+"."+key] = sha
		head := fmt.Sprintf("%s.%s %dch sha=%s", sub, key, utf8.RuneCountInString(original), sha)
		if replacement, ok := s.readText("append.md"); ok {
			carried := carriedSections(original)
			kept := ""
			if len(carried) > 0 {
				parts := carried
				if mine := strings.TrimSpace(replacement); mine != "" {
					parts = append([]string{mine}, carried...)
				}
				replacement = strings.Join(parts, "\n\n\n") + "\n"
				titles := make([]string, len(carried))
				for i, c := range carried {
					titles[i] = firstLine(c)
				}
				kept = " carried " + swiftList(titles)
			}
			if strings.TrimSpace(replacement) == "" {
				delete(req, key)
				d.removed = append(d.removed, sub+"."+key)
				notes = append(notes, head+" removed")
			} else {
				req[key] = replacement
				d.replaced = append(d.replaced, sub+"."+key)
				notes = append(notes, fmt.Sprintf("%s replaced -> %dch sha=%s%s",
					head, utf8.RuneCountInString(replacement), sha12(replacement), kept))
			}
			changed = true
		} else {
			notes = append(notes, head+" passthrough (no append.md)")
		}
	}

	// The subagent field: put mine in when I have one (saving whatever Desktop sent first);
	// otherwise leave the field alone.
	if hasSub {
		mine, ok, why := s.subagentAppend()
		from := ""
		if original, isText := req[subKey].(string); isText {
			sha := sha12(original)
			s.saveOriginal(original, sha, "subagent-")
			d.originals[sub+"."+subKey] = sha
			from = fmt.Sprintf(" %dch sha=%s", utf8.RuneCountInString(original), sha)
		} else if _, present := req[subKey]; present {
			from = " (not text)"
		}
		if _, present := req[subKey]; present {
			d.present = append(d.present, sub+"."+subKey)
		}
		if ok {
			req[subKey] = mine
			d.replaced = append(d.replaced, sub+"."+subKey)
			to := fmt.Sprintf("%dch sha=%s", utf8.RuneCountInString(mine), sha12(mine))
			if from == "" {
				notes = append(notes, fmt.Sprintf("%s.%s set %s", sub, subKey, to))
			} else {
				notes = append(notes, fmt.Sprintf("%s.%s%s replaced -> %s", sub, subKey, from, to))
			}
			changed = true
		} else {
			notes = append(notes, fmt.Sprintf("%s.%s%s passthrough (%s)", sub, subKey, from, why))
		}
	}

	if hasFields {
		for _, field := range fields {
			if _, present := req[field]; present {
				d.present = append(d.present, sub+"."+field)
			}
		}
		if drop := s.dropList(); len(drop) > 0 {
			for _, field := range fields {
				if gone := dropServers(req, field, drop); len(gone) > 0 {
					d.dropped[sub+"."+field] = gone
					notes = append(notes, fmt.Sprintf("%s.%s dropped %s", sub, field, swiftList(gone)))
					changed = true
				}
			}
		}
	}

	if !changed {
		for _, n := range notes {
			s.logLine(n)
		}
		s.note(d, false)
		return nil
	}
	out, err := encodeObject(obj)
	if err != nil {
		s.logLine(sub + " serialize failed, passthrough")
		s.note(d, false)
		return nil
	}
	for _, n := range notes {
		s.logLine(n)
	}
	s.note(d, true)
	return out
}

// passWhy is "off" when the off switch exists, "schema" when the schema file holds what this
// build does not read, and "" when the line may be rewritten.
func (s *shim) passWhy() string {
	switch {
	case exists(s.path("off")):
		return whyOff
	case !schemaSupported():
		return whySchema
	}
	return ""
}

// subagentAppend reads subagent-append.md for every message, so an edit applies to the next new
// session. Missing or blank: not ok, with the reason for the log.
func (s *shim) subagentAppend() (text string, ok bool, why string) {
	text, ok = s.readText("subagent-append.md")
	if !ok {
		return "", false, "no subagent-append.md"
	}
	if strings.TrimSpace(text) == "" {
		return "", false, "subagent-append.md blank"
	}
	return text, true, ""
}

func carriedSections(original string) []string {
	var out, cur []string
	open := false
	flush := func() {
		if open {
			out = append(out, strings.TrimSpace(strings.Join(cur, "\n")))
		}
		cur, open = nil, false
	}
	for _, line := range strings.Split(original, "\n") {
		if hasPrefixChar(line, "#") || hasPrefixChar(line, "<") {
			flush()
		}
		if slices.ContainsFunc(carryPrefixes, func(p string) bool { return hasPrefixChar(line, p) }) {
			cur, open = []string{line}, true
		} else if open {
			cur = append(cur, line)
		}
	}
	flush()
	return out
}

// dropList reads drop-servers for every message: one name per line, # starts a comment.
// Names are compared after normName, so "Claude Browser" and "claude_browser" are the same.
func (s *shim) dropList() map[string]bool {
	text, ok := s.readText("drop-servers")
	if !ok {
		return nil
	}
	names := map[string]bool{}
	for _, raw := range strings.FieldsFunc(text, isNewline) {
		if name := trimBlanks(beforeHash(raw)); name != "" {
			names[normName(name)] = true
		}
	}
	return names
}

// normName lowercases and turns every rune that is not a letter, mark or number into "_".
func normName(name string) string {
	return strings.Map(func(r rune) rune {
		if isAlphanumeric(r) {
			return r
		}
		return '_'
	}, lowercased(name))
}

// dropServers removes the listed servers from req[field] and returns their names. Arrays keep
// their non-string items; objects keep their other keys (checked in sorted key order).
func dropServers(req map[string]any, field string, drop map[string]bool) []string {
	var gone []string
	switch v := req[field].(type) {
	case []any:
		kept := make([]any, 0, len(v))
		for _, item := range v {
			if name, ok := item.(string); ok && drop[normName(name)] {
				gone = append(gone, name)
				continue
			}
			kept = append(kept, item)
		}
		if len(gone) > 0 {
			req[field] = kept
		}
	case map[string]any:
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if drop[normName(name)] {
				delete(v, name)
				gone = append(gone, name)
			}
		}
	}
	return gone
}

func sha12(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:12]
}

// MARK: JSON

// parseObject accepts what the Swift original's JSONSerialization accepted as a top-level object:
// one value and nothing after it but whitespace, valid UTF-8, an optional leading BOM, no unpaired
// surrogate escapes (Go would quietly turn those into U+FFFD). Numbers stay json.Number, so they
// are written back exactly as they came in.
func parseObject(line []byte) (map[string]any, bool) {
	line = bytes.TrimPrefix(line, []byte(bom))
	if !utf8.Valid(line) || hasLoneSurrogate(line) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

func encodeObject(obj map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// hasLoneSurrogate reports a \uD800–\uDFFF escape that is not a high surrogate followed by a low one.
// Backslashes can only appear inside strings in valid JSON; malformed escapes are left to the decoder.
func hasLoneSurrogate(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' {
			continue
		}
		i++ // the escaped character
		if i >= len(b) || b[i] != 'u' {
			continue
		}
		r, ok := hex4(b[i+1:])
		if !ok {
			return false
		}
		i += 4
		switch {
		case r >= 0xD800 && r < 0xDC00:
			if len(b) > i+2 && b[i+1] == '\\' && b[i+2] == 'u' {
				if lo, ok := hex4(b[i+3:]); ok && lo >= 0xDC00 && lo < 0xE000 {
					i += 6
					continue
				}
			}
			return true
		case r >= 0xDC00 && r < 0xE000:
			return true
		}
	}
	return false
}

func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range b[:4] {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}
