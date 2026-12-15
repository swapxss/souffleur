package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Writer is where steps are printed.
type Writer = io.Writer

// Knobs and seams. They are variables so tests can inject failures, use small files and
// shorten waits; nothing else changes them.
var (
	// Absolute paths, so a session's PATH cannot put something else in their place.
	codesignTool = "/usr/bin/codesign"
	cpTool       = "/bin/cp"

	// A file smaller than this is not taken for a real CLI: Desktop's is a few hundred MB,
	// our shim is a few MB, so this tells an original from a leftover shim.
	minOriginalSize int64 = 50_000_000

	// requireTeamSignature makes step 1 refuse a claude that carries no team identifier.
	// Desktop's download is signed by its developer; one signed ad hoc was re-signed by some
	// tool, and backing it up as "the original" would make uninstall give back the wrong
	// bytes. Tests whose stand-in originals are signed ad hoc turn it off.
	requireTeamSignature = true

	preflightTimeout = 10 * time.Second
	toolTimeout      = 2 * time.Minute
	lockWait         = 5 * time.Second

	// rollbackGrace is how far past Deadline a rollback's own tools may run. The forward
	// steps stop at Deadline so there is time left to undo them; the hook sets Deadline
	// five seconds before Claude Code's timeout, and the rollback must fit in that gap.
	rollbackGrace = 4 * time.Second

	// runTool runs one external command and returns what it printed on each stream.
	runTool = execTool

	// stepHook, when set, runs after each step's work and can fail it. Tests use it to fail
	// every step in turn after the step has changed the tree, the worst case for rollback.
	stepHook func(step string) error
)

// errOutOfTime is returned for a tool that was not started, or was stopped, because the
// run reached its deadline (Deadline, plus rollbackGrace during a rollback).
var errOutOfTime = errors.New("stopped: the time this run was given ran out")

// runContext is the context a run's steps use: it ends at Deadline plus grace, or never
// when Deadline is not set.
func runContext(grace time.Duration) (context.Context, context.CancelFunc) {
	if Deadline.IsZero() {
		return context.WithCancel(context.Background())
	}
	return context.WithDeadline(context.Background(), Deadline.Add(grace))
}

// timeLeft cuts d to what is left before Deadline; it is never negative.
func timeLeft(d time.Duration) time.Duration {
	if !Deadline.IsZero() {
		d = min(d, time.Until(Deadline))
	}
	return max(d, 0)
}

func execTool(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	// A child that leaves a grandchild holding the pipes must not hang the install.
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}

// toolError keeps a failed tool's own output. The shell installer this replaces sent
// codesign's output to /dev/null, so a failure there left nothing to go on.
type toolError struct {
	cmd    string
	err    error
	output string
}

func (e *toolError) Error() string {
	if e.output == "" {
		return fmt.Sprintf("%s: %v", e.cmd, e.err)
	}
	return fmt.Sprintf("%s: %v: %s", e.cmd, e.err, e.output)
}

func (e *toolError) Unwrap() error { return e.err }

// tool runs name with a time limit and returns its stdout; on failure the error carries the
// command line and everything it printed.
func tool(ctx context.Context, name string, args ...string) ([]byte, error) {
	stdout, _, err := toolOutput(ctx, name, args...)
	return stdout, err
}

// toolOutput is tool that also returns what the command printed on stderr.
func toolOutput(parent context.Context, name string, args ...string) (stdout, stderr []byte, err error) {
	if parent.Err() != nil {
		return nil, nil, &toolError{cmd: commandLine(name, args), err: errOutOfTime}
	}
	ctx, cancel := context.WithTimeout(parent, toolTimeout)
	defer cancel()
	stdout, stderr, err = runTool(ctx, name, args...)
	if err != nil {
		switch {
		case parent.Err() != nil:
			err = fmt.Errorf("%w (%v)", errOutOfTime, err)
		case ctx.Err() != nil:
			err = fmt.Errorf("no result within %s (%v)", toolTimeout, err)
		}
		return stdout, stderr, &toolError{cmd: commandLine(name, args), err: err, output: joinOutput(stderr, stdout)}
	}
	return stdout, stderr, nil
}

func commandLine(name string, args []string) string {
	parts := []string{name}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n\"'") {
			a = strconv.Quote(a)
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}

func joinOutput(streams ...[]byte) string {
	var parts []string
	for _, s := range streams {
		if t := strings.TrimSpace(string(s)); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// cloneFile copies one file with its mode. On macOS it asks cp for a clone first, which
// costs nothing on APFS; if that fails it falls back to a plain copy and reports both
// failures when the plain copy fails too. GNU cp reads -c as something else, so Linux
// only gets the plain copy.
func cloneFile(ctx context.Context, src, dst string) error {
	return copyWithCp(ctx, dst, "-p", src, dst)
}

// cloneTree copies a directory tree the same way.
func cloneTree(ctx context.Context, src, dst string) error {
	return copyWithCp(ctx, dst, "-R", "-p", src, dst)
}

func copyWithCp(ctx context.Context, dst string, args ...string) error {
	if runtime.GOOS == "darwin" {
		_, cloneErr := tool(ctx, cpTool, append([]string{"-c"}, args...)...)
		if cloneErr == nil || errors.Is(cloneErr, errOutOfTime) {
			return cloneErr
		}
		if err := os.RemoveAll(dst); err != nil {
			return errors.Join(cloneErr, err)
		}
		if _, err := tool(ctx, cpTool, args...); err != nil {
			return errors.Join(cloneErr, err)
		}
		return nil
	}
	_, err := tool(ctx, cpTool, args...)
	return err
}

// sign signs path ad hoc with the hardened runtime and the given entitlements, the way
// Desktop's own CLI is signed apart from the identity. extra goes to codesign before the path.
func sign(ctx context.Context, path, entitlements string, extra ...string) error {
	args := append([]string{"-f", "-s", "-", "--options", "runtime", "--entitlements", entitlements}, extra...)
	_, err := tool(ctx, codesignTool, append(args, path)...)
	return err
}

// verifyBundle is the check some tools use to decide whether a bundle is intact.
func verifyBundle(ctx context.Context, app string) error {
	_, err := tool(ctx, codesignTool, "-v", "--deep", "--strict", app)
	return err
}

// teamIdentifier returns the team identifier exe is signed with, "" when it is signed ad
// hoc or by Apple's platform (codesign -dv prints "TeamIdentifier=not set" for both).
// An unsigned file is an error.
func teamIdentifier(ctx context.Context, exe string) (string, error) {
	stdout, stderr, err := toolOutput(ctx, codesignTool, "-dv", exe)
	if err != nil {
		return "", err
	}
	return parseTeamIdentifier(string(stderr) + "\n" + string(stdout)), nil
}

// parseTeamIdentifier reads codesign -dv's report, one "Key=value" per line.
func parseTeamIdentifier(report string) string {
	team, adhoc := "", false
	for _, line := range strings.Split(report, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "TeamIdentifier":
			if v != "not set" {
				team = v
			}
		case "Signature":
			adhoc = adhoc || v == "adhoc"
		}
	}
	if adhoc {
		return ""
	}
	return team
}

const emptyPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict/></plist>
`

// extractEntitlements writes exe's entitlements to a temporary plist and returns its path
// and how many keys it holds. A signed file without entitlements gives an empty plist; an
// unsigned one is an error, because re-signing it without the entitlements Desktop's CLI
// needs would give a binary the hardened runtime kills.
func extractEntitlements(ctx context.Context, exe string) (path string, keys int, err error) {
	out, err := tool(ctx, codesignTool, "-d", "--entitlements", "-", "--xml", exe)
	if err != nil {
		return "", 0, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		out = []byte(emptyPlist)
	}
	f, err := os.CreateTemp("", "souffleur-entitlements-*.plist")
	if err != nil {
		return "", 0, err
	}
	_, werr := f.Write(out)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return "", 0, fmt.Errorf("write %s: %w", f.Name(), err)
	}
	return f.Name(), bytes.Count(out, []byte("<key>")), nil
}

var versionPattern = regexp.MustCompile(`[0-9]+\.[0-9]+`)

// preflight runs a staged shim with --version. The shim finds the real CLI beside it and
// execs it, so a pass means both start.
func preflight(parent context.Context, staged string) (string, error) {
	cmd := commandLine(staged, []string{"--version"})
	if parent.Err() != nil {
		return "", &toolError{cmd: cmd, err: errOutOfTime}
	}
	ctx, cancel := context.WithTimeout(parent, preflightTimeout)
	defer cancel()
	stdout, stderr, err := runTool(ctx, staged, "--version")
	switch {
	case parent.Err() != nil:
		return "", &toolError{cmd: cmd, err: errOutOfTime}
	case ctx.Err() != nil:
		return "", fmt.Errorf("%s did not finish within %s", cmd, preflightTimeout)
	case err != nil:
		return "", &toolError{cmd: cmd, err: err, output: joinOutput(stderr, stdout)}
	}
	if !versionPattern.Match(stdout) {
		return "", fmt.Errorf("%s printed no version: %q", cmd, clip(joinOutput(stdout, stderr), 200))
	}
	return firstLine(stdout), nil
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// permissionDenied reports whether err is macOS refusing a write, either from a system
// call or in the output of a tool.
func permissionDenied(err error) bool {
	return errors.Is(err, syscall.EPERM) || (err != nil && strings.Contains(err.Error(), "Operation not permitted"))
}
