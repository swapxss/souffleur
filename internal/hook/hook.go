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

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/install"
	"github.com/swapxss/souffleur/internal/marker"
	"github.com/swapxss/souffleur/internal/proc"
)

// Values of the report's "action" field.
const (
	ActionNone        = "none"
	ActionOff         = "off"
	ActionNoConsent   = "no-consent"
	ActionSpare       = "spare"
	ActionInstalling  = "installing" // provisional: written before an install, upgrade or uninstall starts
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

	// budget is how long the hook may take. Claude Code kills it at 30 seconds; stopping
	// installs at 25 leaves time to roll back and write the report.
	budget = 25 * time.Second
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
	now           = time.Now // the clock of the give-up and back-off rules
	targetFor     = install.TargetForCLI
	installedIn   = install.Target.Installed
	installTo     = install.InstallIfUnchanged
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
	install.Deadline = start.Add(budget)
	in, _ := readInput(stdin, inputTimeout) // without a session id there is no report to put the error in
	r := &Report{
		V:       1,
		At:      start.UTC().Format(time.RFC3339),
		Build:   build.Version,
		Source:  in.Source,
		stage:   "start",
		session: in.SessionID,
		start:   start,
	}
	r.guard(decide)
	_ = writeReport(in.SessionID, r.final()) // nowhere left to report a failure to write the report
	housekeep(in.SessionID, r)
}

// housekeep is step 11. It runs after the final report is written, so a hook stopped
// while pruning still leaves that report, and a panic here cannot change it.
func housekeep(id string, r *Report) {
	defer func() { _ = recover() }()
	pruneSessions(id)
	if r.Surface == install.KindDesktop {
		// A Desktop update leaves the old version directory's backup behind, a clone of
		// a CLI of about 300 MB. The hook runs at every Desktop session, so the backup goes
		// without anyone having to run a command.
		pruneBackups()
	}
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

// decide is design.md "The hook", steps 5 to 10.
func decide(r *Report) {
	r.stage = "find-cli"
	cli, err := proc.FindCLI(processTable(), selfPid())
	if err != nil {
		r.fail(err, nil)
		return
	}
	r.CLI = cli.Exe
	m := r.readMarker(cli)

	r.stage = "classify"
	t, ok := targetFor(cli.Exe)
	if !ok {
		r.Surface, r.Action = SurfaceOther, ActionNone
		return
	}
	r.Surface, r.Key = t.Kind, t.Key
	if t.Key == "" {
		r.Action = ActionNone
		r.Error = "this CLI is one of Desktop's fixed-path copies, and the version directory it was copied from is gone; there is nothing to install into"
		return
	}
	if t.Kind != install.KindDesktop {
		// An SSH host is set up by hand with `souffleur install`: Desktop may leave plugin
		// hooks out there, so the hook only reports.
		r.Action = ActionNone
		return
	}
	decideDesktop(r, t, m)
}

// decideDesktop is step 8 for a Desktop CLI, in design.md's order.
func decideDesktop(r *Report, t install.Target, m marker.Marker) {
	r.Action = ActionNone
	// A requested restore comes before everything else: before "marker ours and build
	// equals ours", which every session of a working install passes, and before `off`,
	// which /souffleur desktop off does not undo. Restoring is an opt-out, and it agrees
	// with everything passing through.
	if config.Exists("uninstall") {
		restore(r, t)
		return
	}
	if config.Off() {
		r.Action = ActionOff
		return
	}
	switch r.Marker.State {
	case marker.StateUnknownProtocol:
		r.Error = fmt.Sprintf("the shim speaks marker protocol v=%d; this build understands v=%d and leaves it alone (update the plugin, or replace the shim with souffleur install)", m.V, marker.Version)
		return
	case marker.StateNewerSchema:
		r.Error = fmt.Sprintf("the shim (build %s) understands config schema %d; this build understands %d and leaves it alone (update the plugin)", m.Build, m.Schema, config.Schema)
		return
	}
	if n, ok := config.ReadSchema(); !ok || n > config.Schema {
		r.Error = fmt.Sprintf("%s does not hold a config schema this build understands (up to %d); a newer souffleur wrote it", config.Path("schema"), config.Schema)
		return
	}
	ours := r.Marker.State == marker.StateOurs
	if ours && m.Build == build.Version {
		return
	}

	r.stage = "inspect"
	rec, installed, adopted := installedIn(t)
	if installed {
		if !ours {
			// Started before the shim went in: Desktop keeps one CLI prewarmed.
			r.Action = ActionSpare
			return
		}
		upgrade(r, t, rec)
		return
	}
	if !config.Exists("consent") {
		r.Action = ActionNoConsent
		return
	}
	freshInstall(r, t, adopted)
}

// upgrade is step 8.6: our shim of another build is installed and runs this session. Only a
// strictly newer version is installed automatically.
func upgrade(r *Report, t install.Target, rec install.Record) {
	switch c := compareBuilds(rec.Build, build.Version); {
	case rec.Build == build.Version:
		// The shim on disk is already ours; this CLI started before it was upgraded.
	case c > 0:
		// A newer shim is never replaced by an older hook, whatever consent says: a
		// session can meet an older plugin build after a rollback or with a stale cache.
		r.Error = fmt.Sprintf("installed build %s is newer than this build %s; the hook leaves it alone (update the plugin)", rec.Build, build.Version)
	case c == 0:
		// The same version from another commit carries no order: two plugin copies (a
		// development checkout and the release, say) would replace each other's shim at every
		// session.
		r.Error = fmt.Sprintf("installed build %s has the same version as this build %s, from another commit; the hook does not replace it, `souffleur install` replaces it by hand", rec.Build, build.Version)
	case !config.Exists("consent"):
		r.Error = fmt.Sprintf("installed build %s, not upgraded: Desktop is not opted in", rec.Build)
	default:
		h, size := loadHeal(t.Key), fileSize(t.Exe)
		if !r.backedOff(t, h, size) {
			r.attempt(t, "upgrade", rec.Build, &h, size)
		}
	}
}

// freshInstall is step 8.8: nothing of ours is in the version directory and consent is
// given. adopted means an earlier tool's shim is there, which install takes over; that is
// not a fresh install, so the give-up rule does not apply to it.
func freshInstall(r *Report, t install.Target, adopted bool) {
	r.stage = "give-up-rule"
	h, size := loadHeal(t.Key), fileSize(t.Exe)
	if r.backedOff(t, h, size) {
		return
	}
	at := now()
	if first, ok := h.givesUp(at); ok && !adopted {
		r.Action = ActionGaveUp
		r.Error = fmt.Sprintf("%s needed a third fresh install within %d days of the first (%s); something keeps undoing it, so the hook stopped reinstalling (%s)",
			t.Key, int(giveUpWindow/(24*time.Hour)), first.UTC().Format(time.RFC3339), tryAgain(t.Key))
		return
	}
	if r.attempt(t, "install", "", &h, size) != ActionInstalled {
		return
	}
	h.installed(at)
	if err := saveHeal(t.Key, h); err != nil {
		r.note("could not record the install for the give-up rule: " + err.Error())
	}
}

// backedOff is step 9: three failures in a row at one step against the same CLI file, by
// this build, stop the hook from trying again until the file or the build changes or the
// state is cleared.
func (r *Report) backedOff(t install.Target, h healState, size int64) bool {
	step := h.backedOff(size, build.Version)
	if step == "" {
		return false
	}
	r.Action = ActionGaveUp
	r.Error = fmt.Sprintf("installing the shim into %s failed %d times in a row at step %s with the CLI file unchanged, so the hook stopped trying (%s)",
		t.Key, h.Failures, step, tryAgain(t.Key))
	return true
}

// attempt installs or upgrades t and records the outcome in the report and in the
// back-off state. op is "install" or "upgrade"; seen is the build decideDesktop found
// installed, "" for none, and install does nothing when t holds something else once it has
// the lock. Install's step-by-step output goes into the report on failure and nowhere else.
func (r *Report) attempt(t install.Target, op, seen string, h *healState, size int64) string {
	r.stage = "self"
	self, err := selfExe()
	if err != nil {
		r.fail(err, nil)
		return ""
	}
	r.provisional(op)
	r.stage = op
	var out tailBuffer
	action, err := installTo(t, self, seen, &out)
	if err != nil {
		r.fail(err, out.Bytes())
		// A busy lock says nothing about this directory; only real failures count.
		if r.Action == ActionFailed {
			h.failed(r.Step, size, build.Version, now())
			if err := saveHeal(t.Key, *h); err != nil {
				r.note("could not record the failure for the back-off rule: " + err.Error())
			}
		}
		return ""
	}
	if action == "" || action == ActionNone {
		// Another session installed or upgraded t while this one waited for the lock. Its own
		// run keeps the heal state; h was read before that and would overwrite it.
		r.Action = ActionNone
		return ActionNone
	}
	r.Action = action
	if h.succeeded() && action != ActionInstalled {
		// A fresh install saves the state itself, with its timestamp.
		if err := saveHeal(t.Key, *h); err != nil {
			r.note("could not reset the back-off state: " + err.Error())
		}
	}
	return action
}

// restore uninstalls t when it holds a shim, then deletes the uninstall request once no
// version directory on this machine holds one.
func restore(r *Report, t install.Target) {
	r.stage = "inspect"
	if _, ok, adopted := installedIn(t); ok || adopted {
		r.provisional("uninstall")
		r.stage = "uninstall"
		var out tailBuffer
		if err := uninstallFrom(t, &out); err != nil {
			r.fail(err, out.Bytes())
			return
		}
		r.Action = ActionUninstalled
		clearHeal(t.Key) // a person asked for this; it does not count against either rule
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

// readMarker fills the report's marker for this CLI and returns what it parsed.
func (r *Report) readMarker(cli proc.Proc) marker.Marker {
	raw := os.Getenv(marker.Env)
	m, state := marker.State(raw, cli.Pid, config.Schema)
	r.Marker = MarkerReport{Present: raw != "", State: state, Valid: state == marker.StateOurs}
	if raw == "" {
		return m
	}
	r.Marker.V, r.Marker.Schema = m.V, m.Schema
	r.Marker.Pid, r.Marker.Build, r.Marker.Mode, r.Marker.Why = m.Pid, m.Build, m.Mode, m.Why
	// Step 7. A marker without a dir comes from a shim older than the key; nothing can be
	// told from it, so sameDir stays out of the report and there is no warning.
	if m.Dir == "" {
		return m
	}
	same := m.Dir == config.DirHash()
	r.Marker.SameDir = &same
	if state == marker.StateOurs && !same {
		r.note(fmt.Sprintf("the shim reads another config directory than this hook (%s): SOUFFLEUR_DIR differs between Desktop's environment and Claude Code's; set it where Desktop is started (launchctl setenv) or nowhere", config.Dir()))
	}
	return m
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
