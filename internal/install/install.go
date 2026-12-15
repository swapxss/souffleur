package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
)

// Actions written to state/installs.jsonl and returned by Install.
const (
	actionNone        = "none"
	actionInstalled   = "installed"
	actionUpgraded    = "upgraded"
	actionUninstalled = "uninstalled"
	actionFailed      = "failed"
)

// install installs or upgrades. seen, when not nil, is the build the caller found installed
// in t before it took the lock ("" for none, as Installed reports it): when t holds something
// else by the time the lock is taken, another run changed it in the meantime, and nothing is
// done.
func install(t Target, self string, seen *string, out Writer) (string, error) {
	return withLock(t, "install", out, func(r *run) (string, string, error) {
		if seen != nil {
			if rec, _, _ := t.installed(); rec.Build != *seen {
				r.printf("  %-12s %s is installed now, where %s was when this run was decided: another run "+
					"changed it while this one waited for the lock, so it is left alone\n",
					"check", installedBuild(rec.Build), installedBuild(*seen))
				return actionNone, rec.Layout, nil
			}
		}
		switch t.Kind {
		case KindDesktop:
			return installDesktop(r, self)
		case KindSSH:
			return installSSH(r, self)
		}
		return "", "", &StepError{Step: "check", Err: fmt.Errorf("unknown target kind %q", t.Kind)}
	})
}

// installedBuild words a build as install's expectation check prints it.
func installedBuild(b string) string {
	if b == "" {
		return "no shim of ours"
	}
	return "build " + b
}

func uninstall(t Target, out Writer) error {
	_, err := withLock(t, "uninstall", out, func(r *run) (string, string, error) {
		switch t.Kind {
		case KindDesktop:
			return uninstallDesktop(r)
		case KindSSH:
			return uninstallSSH(r)
		}
		return "", "", &StepError{Step: "check", Err: fmt.Errorf("unknown target kind %q", t.Kind)}
	})
	return err
}

// run carries one install, upgrade or uninstall: where it prints, what it logs, and the
// context its tools run under.
type run struct {
	t     Target
	out   io.Writer
	op    string // "install", "upgrade" or "uninstall"; an install can turn into an upgrade
	start time.Time
	// ctx ends at Deadline; a rollback switches it to one that ends rollbackGrace later.
	ctx   context.Context
	grace context.Context
}

// withLock takes the target's lock, runs f and appends the outcome to state/installs.jsonl.
// f returns the action, the layout it left, and an error.
func withLock(t Target, op string, out Writer, f func(*run) (string, string, error)) (string, error) {
	if out == nil {
		out = io.Discard
	}
	ctx, cancel := runContext(0)
	defer cancel()
	grace, cancelGrace := runContext(rollbackGrace)
	defer cancelGrace()
	r := &run{t: t, out: out, op: op, start: time.Now(), ctx: ctx, grace: grace}
	r.printf("%s %s %s (%s)\n", op, t.Kind, t.Key, t.Exe)
	wait := timeLeft(lockWait)
	unlock, err := lockTarget(t)
	if errors.Is(err, ErrBusy) {
		r.printf("  %-12s another install holds %s; gave up after %s\n", "lock", lockPath(t), wait.Round(time.Millisecond))
		return "", ErrBusy
	}
	if err != nil {
		r.printf("  %-12s failed: %v\n", "lock", err)
		err = &StepError{Step: "lock", Err: err}
		r.log(actionFailed, "", err)
		return "", err
	}
	defer unlock()

	action, layout, err := f(r)
	if err != nil {
		r.log(actionFailed, layout, err)
		return "", err
	}
	if action != actionNone {
		r.log(action, layout, nil)
		r.printf("  %s in %.1f s\n", action, time.Since(r.start).Seconds())
	}
	return action, nil
}

func (r *run) printf(format string, args ...any) { fmt.Fprintf(r.out, format, args...) }

type step struct {
	name string
	do   func() (detail string, err error)
}

// seq runs steps in order and prints each. It stops at the first failure and returns it as
// a *StepError naming the step.
func (r *run) seq(steps ...step) error {
	for _, s := range steps {
		began := time.Now()
		detail, err := s.do()
		// Durations show where the hook's budget goes (installs stop at 25 of Claude Code's 30
		// seconds): on a 300 MB CLI the preflight, the first launch of a freshly signed binary,
		// takes the largest share.
		detail += fmt.Sprintf(" (%.2f s)", time.Since(began).Seconds())
		if err == nil && stepHook != nil {
			err = stepHook(s.name)
		}
		if err != nil {
			r.printf("  %-12s failed: %v\n", s.name, err)
			return &StepError{Step: s.name, Err: err}
		}
		r.printf("  %-12s %s\n", s.name, detail)
	}
	return nil
}

// undo runs rollback steps. They print under "rollback", stepHook never fails them, and
// their tools may run rollbackGrace past Deadline: the forward steps stopped at Deadline so
// that this has time to finish.
func (r *run) undo(steps ...step) error {
	r.ctx = r.grace
	for _, s := range steps {
		detail, err := s.do()
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		r.printf("  %-12s %s\n", "rollback", detail)
	}
	return nil
}

// rolledBack attaches the outcome of a rollback to the error that caused it, keeping the
// step that failed.
func (r *run) rolledBack(err error, rbErr error) error {
	if rbErr == nil {
		return err
	}
	r.printf("  %-12s failed: %v\n", "rollback", rbErr)
	var se *StepError
	if errors.As(err, &se) {
		return &StepError{Step: se.Step, Err: errors.Join(se.Err, fmt.Errorf("rollback failed: %w", rbErr))}
	}
	return errors.Join(err, fmt.Errorf("rollback failed: %w", rbErr))
}

// logLine is one line of state/installs.jsonl.
type logLine struct {
	At     string `json:"at"`
	Op     string `json:"op"`
	Action string `json:"action"`
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Exe    string `json:"exe"`
	Build  string `json:"build"`
	Layout string `json:"layout,omitempty"`
	Step   string `json:"step,omitempty"`
	Error  string `json:"error,omitempty"`
	Ms     int64  `json:"ms"`
}

func installsLog() string { return config.Path("state", "installs.jsonl") }

// log appends the outcome. The log is a history, not part of the install, so failing to
// write it is printed and does not undo anything.
func (r *run) log(action, layout string, err error) {
	l := logLine{
		At: now(), Op: r.op, Action: action, Kind: r.t.Kind, Key: r.t.Key, Exe: r.t.Exe,
		Build: build.Version, Layout: layout, Ms: time.Since(r.start).Milliseconds(),
	}
	if err != nil {
		var se *StepError
		if errors.As(err, &se) {
			l.Step = se.Step
		}
		l.Error = err.Error()
	}
	if werr := appendLine(installsLog(), l); werr != nil {
		r.printf("  warning: could not append to %s: %v\n", installsLog(), werr)
	}
}

func appendLine(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	// One write per line, so lines from two targets installing at once do not interleave.
	_, werr := f.Write(append(b, '\n'))
	return errors.Join(werr, f.Close())
}

// newRecord is the record for an install of this build. backup is the absolute path of
// the backup directory, "" when there is none.
func newRecord(layout, originalSHA, backup string) Record {
	rec := Record{V: 1, Build: build.Version, Layout: layout, InstalledAt: now(), Backup: backup}
	rec.Original.SHA256 = originalSHA
	return rec
}

// executableKind names the executable format from a file's first bytes; "" when it is
// neither Mach-O nor ELF.
func executableKind(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var b [4]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return "", nil
	}
	switch string(b[:]) {
	case "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe",
		"\xca\xfe\xba\xbe", "\xbe\xba\xfe\xca", "\xca\xfe\xba\xbf", "\xbf\xba\xfe\xca":
		return "Mach-O", nil
	case "\x7fELF":
		return "ELF", nil
	}
	return "", nil
}

// checkOriginal is step 1 for both layouts: exe is a large executable of an accepted
// format and nothing has been staged beside it yet. Its sha256 is taken by the step that
// reads the whole file anyway (the backup, or the copy on an SSH host).
func checkOriginal(t Target, formats ...string) (detail string, err error) {
	fi, err := os.Lstat(t.Exe)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", t.Exe)
	}
	kind, err := executableKind(t.Exe)
	if err != nil {
		return "", err
	}
	if !contains(formats, kind) {
		return "", fmt.Errorf("%s is not a %s executable", t.Exe, joinOr(formats))
	}
	if fi.Size() <= minOriginalSize {
		return "", fmt.Errorf("%s is %d bytes, smaller than any real CLI (%d); refusing to treat it as the original", t.Exe, fi.Size(), minOriginalSize)
	}
	if _, err := os.Lstat(t.realPath()); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s already exists", t.realPath())
	}
	return fmt.Sprintf("%s, %s", kind, megabytes(fi.Size())), nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s && s != "" {
			return true
		}
	}
	return false
}

func joinOr(list []string) string {
	s := ""
	for i, x := range list {
		if i > 0 {
			s += " or "
		}
		s += x
	}
	return s
}

func megabytes(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }

// checkSelf runs in every check step that is followed by staging the shim, so a wrong path
// fails before anything is copied or backed up.
func checkSelf(self string) error {
	if !isRegular(self) {
		return fmt.Errorf("the binary to install, %s, is not a regular file", self)
	}
	return nil
}

// stageShim copies self to dst with mode 755. Signing, where the layout needs it, is the
// caller's.
func stageShim(ctx context.Context, self, dst string) error {
	if err := removeIfExists(dst); err != nil {
		return err
	}
	if err := cloneFile(ctx, self, dst); err != nil {
		return err
	}
	return os.Chmod(dst, 0o755)
}
