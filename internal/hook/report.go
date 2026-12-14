package hook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/install"
)

// keepReports is how many session reports stay in state/sessions.
const keepReports = 200

// maxPart caps each piece of the report's error field (the message, install's output,
// a panic's stack), so a chatty tool cannot bloat the report.
const maxPart = 4 << 10

// Report is state/sessions/<session_id>.json (design.md, "The report").
type Report struct {
	V       int          `json:"v"`
	At      string       `json:"at"`
	Build   string       `json:"build"`
	Source  string       `json:"source"`
	Surface string       `json:"surface"`
	CLI     string       `json:"cli"`
	Key     string       `json:"key"`
	Marker  MarkerReport `json:"marker"`
	Action  string       `json:"action"`
	Step    string       `json:"step"`
	Error   string       `json:"error"`
	MS      int64        `json:"ms"`

	stage   string    // where decide is, so a failure or panic can name it
	session string    // the session id, for the provisional report
	start   time.Time // when the hook started, for ms
	notes   []string  // facts that go into error after whatever the decision put there
}

// MarkerReport is what the hook saw of SOUFFLEUR_SHIM. State is one of the marker
// package's states; it stays empty when the hook failed before it found the CLI, since a
// marker's state depends on that CLI's pid. V, Schema, Pid, Build, Mode and Why are the
// marker's own values (zero when it had none). SameDir says whether the marker's dir hash is
// that of the hook's own config directory; it is left out (null to a reader) when the marker
// has no dir, as from a shim older than the key, since nothing can be told from that.
type MarkerReport struct {
	Present bool   `json:"present"`
	State   string `json:"state"`
	Valid   bool   `json:"valid"`
	V       int    `json:"v"`
	Schema  int    `json:"schema"`
	Pid     int    `json:"pid"`
	Build   string `json:"build"`
	Mode    string `json:"mode"`
	Why     string `json:"why"`
	SameDir *bool  `json:"sameDir,omitempty"`
}

// note adds a fact to the report's error without hiding what the decision says there.
func (r *Report) note(msg string) { r.notes = append(r.notes, msg) }

// final is the report as written: the notes follow the decision's own error, so a
// reader that prefixes error with step still puts the step before the error it belongs to.
func (r *Report) final() *Report {
	c := *r
	parts := append([]string{}, r.notes...)
	if c.Error != "" {
		parts = append([]string{c.Error}, parts...)
	}
	c.Error = strings.Join(parts, "\n")
	c.MS = time.Since(r.start).Milliseconds()
	return &c
}

// provisional writes the report as it stands with action "installing" and the step about
// to start. Claude Code kills a hook that outlives its timeout without warning; this way
// a hook stopped mid-install still leaves a report saying where it was.
func (r *Report) provisional(step string) {
	c := r.final()
	c.Action, c.Step = ActionInstalling, step
	_ = writeReport(r.session, c) // the final write is what matters; nowhere to report this
}

// guard runs f and turns a panic into a failed report.
func (r *Report) guard(f func(*Report)) {
	defer func() {
		if p := recover(); p != nil {
			// The top of the stack says where; keep that end.
			stack := debug.Stack()
			stack = stack[:min(len(stack), maxPart)]
			r.Action, r.Step = ActionFailed, r.stage
			r.Error = "panic: " + clip(fmt.Sprint(p), maxPart) + "\n" + string(stack)
		}
	}()
	f(r)
}

// fail records err at the current stage. A busy lock is its own action; an install
// error names its own step; out is the tail of what install printed.
func (r *Report) fail(err error, out []byte) {
	r.Step = r.stage
	if errors.Is(err, install.ErrBusy) {
		r.Action, r.Error = ActionBusy, err.Error()
		return
	}
	r.Action = ActionFailed
	msg := err.Error()
	var se *install.StepError
	if errors.As(err, &se) && se.Step != "" {
		r.Step = se.Step
		if se.Err != nil {
			msg = se.Err.Error()
		}
	}
	msg = clip(msg, maxPart)
	if len(out) > 0 {
		msg += "\n--- output ---\n" + strings.TrimRight(string(out), "\n")
	}
	r.Error = msg
}

// clip keeps the end of s, where the error that stopped things usually is.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// validSessionID is design.md's [A-Za-z0-9_-]{1,128}; anything else could leave the
// sessions directory or collide with temporary files.
func validSessionID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range []byte(id) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// writeReport writes the report for a valid session id. It does not prune: pruning
// happens once, after the final report, in housekeep.
func writeReport(id string, r *Report) error {
	if !validSessionID(id) {
		return nil
	}
	// Paths and tool output often hold < > &; keep them readable for a person with cat.
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return err
	}
	return writeAtomic(config.Path("state", "sessions"), id+".json", b.Bytes())
}

// pruneSessions keeps keepReports session reports and keepReports compose records: the
// current session's, however old (the mod still reads and rewrites them), and the newest
// keepReports-1 others. The mod prunes its records to the same count, and cannot delete files
// on Claude Code before 2.1.345, so the hook prunes both.
func pruneSessions(id string) {
	name := id + ".json"
	_ = prune(config.Path("state", "sessions"), name, keepReports)
	_ = prune(config.Path("state", "compose"), name, keepReports)
}

// writeAtomic replaces dir/name in one rename, so the mod and status never read half a file.
func writeAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+name+".*.tmp")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Join(dir, name), err)
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", filepath.Join(dir, name), err)
	}
	return nil
}

// prune leaves keep reports in dir counting keepName, which it never removes: the newest
// keep-1 others by modification time stay.
func prune(dir, keepName string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type report struct {
		name string
		mod  time.Time
	}
	var others []report
	for _, e := range entries {
		n := e.Name()
		if n == keepName || !e.Type().IsRegular() || strings.HasPrefix(n, ".") || !strings.HasSuffix(n, ".json") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue // removed by a concurrent prune
		}
		others = append(others, report{n, fi.ModTime()})
	}
	if len(others) < keep {
		return nil
	}
	slices.SortFunc(others, func(a, b report) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return strings.Compare(b.name, a.name)
	})
	for _, old := range others[keep-1:] {
		if err := os.Remove(filepath.Join(dir, old.name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// tailBuffer collects what install prints and keeps only the last maxPart bytes.
// Install may write from the goroutines that copy a tool's stdout and stderr.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > 2*maxPart {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-maxPart:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buf) > maxPart {
		return b.buf[len(b.buf)-maxPart:]
	}
	return b.buf
}
