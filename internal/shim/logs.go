package shim

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// logLimit is the size past which log/shim.log and log/shim.jsonl rotate to .1.
const logLimit = 1 << 20

// Record is one line of log/shim.jsonl: what one shim did, written by the shim just before it
// execs the real CLI when it passes through, or by its filter when the filter ends. Field names in
// the lists are "<subtype>.<field>", for example "initialize.appendSystemPrompt".
type Record struct {
	V         int                 `json:"v"`  // this format; a reader skips records with a V it does not know
	At        string              `json:"at"` // when the record was written, RFC 3339 UTC
	Ms        int64               `json:"ms"` // how long the process writing it had run by then
	Build     string              `json:"build"`
	Pid       int                 `json:"pid"` // the CLI's pid, as in the marker: the shim execs the CLI
	Dir       string              `json:"dir"` // the config directory the shim read
	Real      string              `json:"real"`
	Mode      string              `json:"mode"`                // as in the marker
	Why       string              `json:"why"`                 // as in the marker
	Args      string              `json:"args,omitempty"`      // "env": the CLI's arguments came through CLAUDE_CODE_ARGS_FROM_ENV
	Error     string              `json:"error,omitempty"`     // with spawn-failed and args-env-unparsed: what failed
	Gate      string              `json:"gate,omitempty"`      // "added", "already-set", "not-added"
	Filter    int                 `json:"filter,omitempty"`    // the filter's pid, in rewrite mode
	End       string              `json:"end,omitempty"`       // why the filter stopped: "stdin closed", "pipe broken", "parent gone"
	Present   []string            `json:"present,omitempty"`   // fields the shim looks at that Desktop sent
	Replaced  []string            `json:"replaced,omitempty"`  // set to the config's text (also when absent before)
	Removed   []string            `json:"removed,omitempty"`   // deleted: append.md is blank and nothing was carried over
	Dropped   map[string][]string `json:"dropped,omitempty"`   // field → server names taken out
	Originals map[string][]string `json:"originals,omitempty"` // field → sha12 of each text Desktop sent
	// "<subtype>:off" or "<subtype>:schema" for each kind of control request forwarded unchanged
	// because off existed, or schema was not one this build reads, when it came.
	Passed []string `json:"passed,omitempty"`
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
	unlock, locked := lockLogs(dir)
	defer unlock()
	path := filepath.Join(dir, name)
	f, err := openAppend(path)
	if err != nil {
		return
	}
	// Only the holder of the lock rotates. Without it, two processes that both measured the old
	// file could each rename what they found, and the second would move the first one's fresh
	// file over the rotated megabyte.
	if fi, err := f.Stat(); locked && err == nil && fi.Size() > 0 && fi.Size()+int64(len(b)) > logLimit {
		f.Close()
		os.Rename(path, path+".1")
		if f, err = openAppend(path); err != nil {
			return
		}
	}
	f.Write(b)
	f.Close()
}

// logLockWait bounds the wait for log/.lock. Every append takes well under a millisecond; a
// process stopped while holding the lock must not stall logging, and so the session, for longer.
const logLockWait = 500 * time.Millisecond

// lockLogs takes the flock on log/.lock that every shim and filter holds while it rotates or
// appends, so that no process appends to a file another has just renamed away and no two rotate
// at once. ok is false when the lock could not be had in time; unlock is always safe to call.
func lockLogs(dir string) (unlock func(), ok bool) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return func() {}, false
	}
	deadline := time.Now().Add(logLockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, true // closing the descriptor releases the lock
		}
		if (err != syscall.EWOULDBLOCK && err != syscall.EINTR) || time.Now().After(deadline) {
			f.Close()
			return func() {}, false
		}
		time.Sleep(time.Millisecond)
	}
}

func openAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
}
