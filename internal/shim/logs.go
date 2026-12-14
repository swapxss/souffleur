package shim

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// logLimit is the size past which log/shim.log and log/shim.jsonl rotate to .1.
const logLimit = 1 << 20

// Record is one line of log/shim.jsonl: what one shim process did, written when it ends, or
// just before it execs the real CLI. Field names are "<subtype>.<field>", for example
// "initialize.appendSystemPrompt".
type Record struct {
	V         int                 `json:"v"`  // this format; a reader skips records with a V it does not know
	At        string              `json:"at"` // when the record was written, RFC 3339 UTC
	Ms        int64               `json:"ms"` // how long the shim process had run by then
	Build     string              `json:"build"`
	Pid       int                 `json:"pid"`
	Real      string              `json:"real"`
	Mode      string              `json:"mode"`                // as in the marker
	Why       string              `json:"why"`                 // as in the marker
	Error     string              `json:"error,omitempty"`     // with spawn-failed: what failed
	Gate      string              `json:"gate,omitempty"`      // "added", "already-set", "not-added"
	Child     int                 `json:"child,omitempty"`     // the real CLI's pid when spawned
	Exit      *int                `json:"exit,omitempty"`      // the child's exit code, which the shim exits with
	Signal    int                 `json:"signal,omitempty"`    // the signal that killed the child, raised again on the shim
	Present   []string            `json:"present,omitempty"`   // fields the shim looks at that Desktop sent
	Replaced  []string            `json:"replaced,omitempty"`  // set to the config's text (also when absent before)
	Removed   []string            `json:"removed,omitempty"`   // deleted: append.md is blank and nothing was carried over
	Dropped   map[string][]string `json:"dropped,omitempty"`   // field → server names taken out
	Originals map[string][]string `json:"originals,omitempty"` // field → sha12 of each text Desktop sent
}

// delta is what one rewritten line adds to the record.
type delta struct {
	present, replaced, removed []string
	dropped                    map[string][]string
	originals                  map[string]string
}

// note merges d into the record. Unless the line was actually rewritten, only what Desktop sent
// is kept: a line that failed to serialize went out unchanged.
func (s *shim) note(d delta, applied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &s.rec
	r.Present = appendNew(r.Present, d.present...)
	for field, sha := range d.originals {
		if r.Originals == nil {
			r.Originals = map[string][]string{}
		}
		r.Originals[field] = appendNew(r.Originals[field], sha)
	}
	if !applied {
		return
	}
	r.Replaced = appendNew(r.Replaced, d.replaced...)
	r.Removed = appendNew(r.Removed, d.removed...)
	for field, names := range d.dropped {
		if r.Dropped == nil {
			r.Dropped = map[string][]string{}
		}
		r.Dropped[field] = appendNew(r.Dropped[field], names...)
	}
}

// appendNew appends the items not already in list, in order.
func appendNew(list []string, items ...string) []string {
	for _, it := range items {
		if !slices.Contains(list, it) {
			list = append(list, it)
		}
	}
	return list
}

// finish records how the child ended and writes the record. exit is nil when it was killed.
func (s *shim) finish(exit *int, signal int) {
	s.mu.Lock()
	s.rec.Exit, s.rec.Signal = exit, signal
	s.mu.Unlock()
	s.writeRecord()
}

func (s *shim) writeRecord() {
	s.mu.Lock()
	s.rec.At = time.Now().UTC().Format(time.RFC3339)
	s.rec.Ms = time.Since(s.started).Milliseconds()
	b, err := json.Marshal(&s.rec)
	s.mu.Unlock()
	if err == nil {
		s.appendLog("shim.jsonl", append(b, '\n'))
	}
}

// logLine appends one line to log/shim.log; if that fails, it is skipped.
func (s *shim) logLine(msg string) {
	line := fmt.Sprintf("%s [%d] %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z07:00"), os.Getpid(), msg)
	s.appendLog("shim.log", []byte(line))
}

// appendLog appends b to log/<name>, first moving the file to <name>.1 when b would take it past
// logLimit. Every failure is ignored: a log must never stand between Desktop and its CLI.
func (s *shim) appendLog(name string, b []byte) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	dir := s.path("log")
	// Mkdir, not MkdirAll: a missing config directory means passthrough, so the shim never creates it.
	os.Mkdir(dir, 0o777)
	path := filepath.Join(dir, name)
	f, err := openAppend(path)
	if err != nil {
		return
	}
	if fi, err := f.Stat(); err == nil && fi.Size() > 0 && fi.Size()+int64(len(b)) > logLimit {
		f.Close()
		// Several shim processes share these files. Move only the file this one measured: if
		// another process rotated it meanwhile, path is already a fresh file.
		if cur, err := os.Stat(path); err == nil && os.SameFile(fi, cur) {
			os.Rename(path, path+".1")
		}
		if f, err = openAppend(path); err != nil {
			return
		}
	}
	f.Write(b)
	f.Close()
}

func openAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
}
