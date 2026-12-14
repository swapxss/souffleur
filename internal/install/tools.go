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

	preflightTimeout = 10 * time.Second
	toolTimeout      = 2 * time.Minute
	lockWait         = 5 * time.Second

	// runTool runs one external command and returns what it printed on each stream.
	runTool = execTool

	// stepHook, when set, runs after each step's work and can fail it. Tests use it to fail
	// every step in turn after the step has changed the tree, the worst case for rollback.
	stepHook func(step string) error
)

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
func tool(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), toolTimeout)
	defer cancel()
	stdout, stderr, err := runTool(ctx, name, args...)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no result within %s (%v)", toolTimeout, err)
		}
		return stdout, &toolError{cmd: commandLine(name, args), err: err, output: joinOutput(stderr, stdout)}
	}
	return stdout, nil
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
func cloneFile(src, dst string) error {
	return copyWithCp(dst, "-p", src, dst)
}

// cloneTree copies a directory tree the same way.
func cloneTree(src, dst string) error {
	return copyWithCp(dst, "-R", "-p", src, dst)
}

func copyWithCp(dst string, args ...string) error {
	if runtime.GOOS == "darwin" {
		_, cloneErr := tool(cpTool, append([]string{"-c"}, args...)...)
		if cloneErr == nil {
			return nil
		}
		if err := os.RemoveAll(dst); err != nil {
			return errors.Join(cloneErr, err)
		}
		if _, err := tool(cpTool, args...); err != nil {
			return errors.Join(cloneErr, err)
		}
		return nil
	}
	_, err := tool(cpTool, args...)
	return err
}

// sign signs path ad hoc with the hardened runtime and the given entitlements, the way
// Desktop's own CLI is signed apart from the identity.
func sign(path, entitlements string) error {
	_, err := tool(codesignTool, "-f", "-s", "-", "--options", "runtime", "--entitlements", entitlements, path)
	return err
}

// verifyBundle is the check some tools use to decide whether a bundle is intact.
func verifyBundle(app string) error {
	_, err := tool(codesignTool, "-v", "--deep", "--strict", app)
	return err
}

const emptyPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict/></plist>
`

// extractEntitlements writes exe's entitlements to a temporary plist and returns its path
// and how many keys it holds. A signed file without entitlements gives an empty plist; an
// unsigned one is an error, because re-signing it without the entitlements Desktop's CLI
// needs would give a binary the hardened runtime kills.
func extractEntitlements(exe string) (path string, keys int, err error) {
	out, err := tool(codesignTool, "-d", "--entitlements", "-", "--xml", exe)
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
func preflight(staged string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), preflightTimeout)
	defer cancel()
	stdout, stderr, err := runTool(ctx, staged, "--version")
	cmd := commandLine(staged, []string{"--version"})
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s did not finish within %s", cmd, preflightTimeout)
	}
	if err != nil {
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
