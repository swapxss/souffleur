// Package hook is `souffleur hook`, run by the plugin's SessionStart command hook.
// docs/design.md, "The hook", is the contract.
package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/install"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/marker"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/proc"
)

// Values of the report's "action" field.
const (
	ActionNone        = "none"
	ActionNoConsent   = "no-consent"
	ActionSpare       = "spare"
	ActionInstalled   = "installed"
	ActionUpgraded    = "upgraded"
	ActionUninstalled = "uninstalled"
	ActionBusy        = "busy"
	ActionGaveUp      = "gave-up"
	ActionFailed      = "failed"
)

// SurfaceOther is every CLI that is neither a Desktop nor an SSH-host CLI.
const SurfaceOther = "other"

const (
	// maxInput caps the hook input. Claude Code sends a few hundred bytes.
	maxInput = 1 << 20
	// giveUpAfter is how many fresh installs of one unchanged target the hook makes
	// before it decides something else keeps undoing them.
	giveUpAfter = 2
)

// inputTimeout bounds the wait for stdin. Claude Code writes the input at once; a pipe
// that stays open without a complete object must not hold the session for the whole
// hook timeout.
var inputTimeout = 2 * time.Second

// Seams. Tests replace them to drive every decision without real processes, real
// installs or the real machine's Desktop.
var (
	processTable  = proc.System
	selfPid       = os.Getpid
	selfExe       = executable
	targetFor     = install.TargetForCLI
	installedIn   = install.Target.Installed
	installTo     = install.Install
	uninstallFrom = install.Uninstall
	discover      = install.Discover
	pruneBackups  = install.PruneBackups
)

// Run reads the hook input from stdin and does its work. It writes nothing to stdout or
// stderr and never panics out; the caller exits 0.
func Run(stdin io.Reader) {
	silence()
	defer func() { _ = recover() }()
	run(stdin)
}

// run is Run without the redirection of fd 1 and fd 2, so tests can call it in-process.
func run(stdin io.Reader) {
	start := time.Now()
	in, _ := readInput(stdin, inputTimeout) // without a session id there is no report to put the error in
	if config.Off() {
		return
	}
	r := &Report{
		V:      1,
		At:     start.UTC().Format(time.RFC3339),
		Build:  build.Version,
		Source: in.Source,
		stage:  "start",
	}
	r.guard(decide)
	r.MS = time.Since(start).Milliseconds()
	_ = writeReport(in.SessionID, r) // nowhere left to report a failure to write the report
}

// silence points fd 1 and fd 2 at /dev/null. A SessionStart hook's stdout becomes model
// context, so nothing may reach it even if launch.sh forgot its redirection. Reassigning
// os.Stdout alone would not do: the runtime writes fatal errors straight to fd 2, and
// child processes inherit descriptors, not Go variables.
func silence() {
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		os.Stdout, os.Stderr = nil, nil // writes to a nil *os.File fail without output
		return
	}
	_ = dup2(int(null.Fd()), 1)
	_ = dup2(int(null.Fd()), 2)
	os.Stdout, os.Stderr = null, null
}

// input is the part of the hook input the hook uses.
type input struct {
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
}

// readInput decodes the first JSON object on r. It stops at the end of that object, so it
// does not depend on the writer closing the pipe, and gives up after timeout.
func readInput(r io.Reader, timeout time.Duration) (input, error) {
	if r == nil {
		return input{}, errors.New("read hook input: no stdin")
	}
	type result struct {
		in  input
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		var in input
		err := json.NewDecoder(io.LimitReader(r, maxInput)).Decode(&in)
		done <- result{in, err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return input{}, fmt.Errorf("read hook input from stdin (at most %d bytes): %w", maxInput, res.err)
		}
		return res.in, nil
	case <-time.After(timeout):
		return input{}, fmt.Errorf("read hook input from stdin: no complete JSON object within %v", timeout)
	}
}

// decide is design.md "The hook" steps 5 to 9.
func decide(r *Report) {
	r.stage = "find-cli"
	cli, err := proc.FindCLI(processTable(), selfPid())
	if err != nil {
		r.fail(err, nil)
		return
	}
	r.CLI = cli.Exe
	m, pidOK := r.readMarker(cli)

	r.stage = "classify"
	t, ok := targetFor(cli.Exe)
	if !ok {
		r.Surface, r.Action = SurfaceOther, ActionNone
		return
	}
	r.Surface, r.Key = t.Kind, t.Key
	if t.Kind != install.KindDesktop {
		// An SSH host is set up by hand with `souffleur install`: Desktop may leave plugin
		// hooks out there, so the hook only reports.
		r.Action = ActionNone
		return
	}
	if pidOK && m.V != marker.Version {
		r.Action = ActionNone
		r.Error = fmt.Sprintf("the shim speaks marker protocol v=%d; this build understands v=%d and leaves it alone", m.V, marker.Version)
		return
	}
	if n, ok := config.ReadSchema(); !ok || n > config.Schema {
		r.Action = ActionNone
		r.Error = fmt.Sprintf("%s does not hold a config schema this build understands (up to %d); a newer souffleur wrote it", config.Path("schema"), config.Schema)
		return
	}
	decideDesktop(r, t, m)
	pruneBackups()
}

// decideDesktop is step 8 for a Desktop CLI, plus the uninstall flow.
//
// The uninstall check comes first, before "marker valid and build equals ours":
// every session of a working install passes that check, so in the order design.md lists
// them a requested uninstall would never run.
func decideDesktop(r *Report, t install.Target, m marker.Marker) {
	if config.Exists("uninstall") {
		restore(r, t)
		return
	}
	if r.Marker.Valid && m.Build == build.Version {
		r.Action = ActionNone
		return
	}
	if !config.Exists("consent") {
		r.Action = ActionNoConsent
		return
	}
	r.stage = "inspect"
	rec, ok, adopted := installedIn(t)
	switch {
	case ok && !r.Marker.Valid:
		// Started before the shim went in: Desktop keeps one CLI prewarmed.
		r.Action = ActionSpare
	case ok && rec.Build == build.Version:
		// The shim on disk is already ours; this CLI started before it was upgraded.
		r.Action = ActionNone
	case ok || adopted:
		runInstall(r, t)
	default:
		freshInstall(r, t)
	}
}

// restore uninstalls t when it holds a shim, then deletes the uninstall request once no
// version directory on this machine holds one.
func restore(r *Report, t install.Target) {
	r.stage = "inspect"
	r.Action = ActionNone
	if _, ok, adopted := installedIn(t); ok || adopted {
		r.stage = "uninstall"
		var out tailBuffer
		if err := uninstallFrom(t, &out); err != nil {
			r.fail(err, out.Bytes())
			return
		}
		r.Action = ActionUninstalled
		clearHeal(t.Key) // a person asked for this; it does not count against the give-up rule
	}
	r.stage = "discover"
	for _, other := range discover() {
		if _, ok, adopted := installedIn(other); ok || adopted {
			return
		}
	}
	if err := os.Remove(config.Path("uninstall")); err != nil && !os.IsNotExist(err) {
		r.Step, r.Error = "remove-uninstall-file", err.Error()
	}
}

// freshInstall installs into a version directory that holds no shim, unless the give-up
// rule says the last installs keep being undone.
func freshInstall(r *Report, t install.Target) {
	r.stage = "give-up-rule"
	size := fileSize(t.Exe)
	h := loadHeal(t.Key)
	if h.FreshInstalls >= giveUpAfter && h.Size == size {
		r.Action = ActionGaveUp
		r.Error = fmt.Sprintf("%s needed a fresh install %d times in a row without changing; something else keeps restoring it, so the hook stopped (delete %s to try again)",
			t.Key, h.FreshInstalls, healPath(t.Key))
		return
	}
	if runInstall(r, t) != ActionInstalled {
		return
	}
	if h.Size != size {
		h = healState{} // a different file sits there now: count from zero
	}
	h.FreshInstalls++
	h.Size = size
	if err := saveHeal(t.Key, h); err != nil {
		r.Step, r.Error = "give-up-rule", err.Error()
	}
}

// runInstall installs or upgrades t and records the outcome. Install's step-by-step
// output goes into the report on failure and nowhere else.
func runInstall(r *Report, t install.Target) string {
	r.stage = "self"
	self, err := selfExe()
	if err != nil {
		r.fail(err, nil)
		return ""
	}
	r.stage = "install"
	var out tailBuffer
	action, err := installTo(t, self, &out)
	if err != nil {
		r.fail(err, out.Bytes())
		return ""
	}
	if action == "" {
		action = ActionNone
	}
	r.Action = action
	return action
}

// readMarker fills the report's marker and says whether its pid matches the CLI. Valid
// in the report also requires a protocol this build understands.
func (r *Report) readMarker(cli proc.Proc) (marker.Marker, bool) {
	raw := os.Getenv(marker.Env)
	if raw == "" {
		return marker.Marker{}, false
	}
	r.Marker.Present = true
	m, ok := marker.Parse(raw)
	if !ok {
		return m, false
	}
	r.Marker.Build, r.Marker.Mode, r.Marker.Why = m.Build, m.Mode, m.Why
	pidOK := m.ValidFor(cli.Pid, cli.PPid)
	r.Marker.Valid = pidOK && m.V == marker.Version
	return m, pidOK
}

func executable() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return p, nil
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return fi.Size()
}
