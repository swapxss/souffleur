package hook

// End-to-end tests run the hook in other processes, because what they check (nothing on
// fd 1 or fd 2, exit 0) is about real file descriptors, and redirecting them inside the
// test binary would swallow the test runner's own output.
//
// Two kinds of child process are used, and neither needs a test-only switch in the
// shipped binary:
//
//  1. The real souffleur, built from ./cmd/souffleur in TestMain, under a real process
//     chain: a stand-in CLI (a link to this test binary placed at a terminal or Desktop
//     path) runs it through /bin/sh -c and a launch script, as Claude Code does. The
//     hook reads this machine's real process table.
//  2. This test binary in "misbehave" mode, which calls Run with seams that write to
//     every output they can reach and then panic. That proves the redirection covers Go
//     writes, raw fd writes, runtime output, child processes and panics.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/install"
	"github.com/swapxss/souffleur/internal/marker"
	"github.com/swapxss/souffleur/internal/proc"
)

const (
	helperEnv       = "SOUFFLEUR_HOOK_TEST_HELPER" // "cli" or "misbehave"
	helperBinEnv    = "SOUFFLEUR_HOOK_TEST_BIN"    // the souffleur binary launch.sh runs
	helperLaunchEnv = "SOUFFLEUR_HOOK_TEST_LAUNCH" // the launch script the stand-in CLI runs
	helperMarkerEnv = "SOUFFLEUR_HOOK_TEST_MARKER" // "exec", "parent", "inherited" or ""

	// devBuild is build.Version in a binary built without -ldflags.
	devBuild = "dev"
)

var (
	souffleurBin string // built by TestMain
	buildErr     error
)

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "cli":
		os.Exit(standInCLI())
	case "misbehave":
		misbehave()
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "souffleur-hook-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create build directory:", err)
		os.Exit(1)
	}
	souffleurBin, buildErr = buildSouffleur(dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// buildSouffleur builds ./cmd/souffleur with the toolchain that built this test.
func buildSouffleur(dir string) (string, error) {
	gobin := "go"
	if root := runtime.GOROOT(); root != "" {
		if p := filepath.Join(root, "bin", "go"); fileExists(p) {
			gobin = p
		}
	}
	out := filepath.Join(dir, "souffleur")
	cmd := exec.Command(gobin, "build", "-o", out, "github.com/swapxss/souffleur/cmd/souffleur")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/souffleur: %v\n%s", err, b)
	}
	return out, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// standInCLI plays the Claude Code CLI: it sets the marker as a shim would have, then
// runs the hook through /bin/sh -c and a launch script, passing its stdio through.
func standInCLI() int {
	pid := 0
	switch os.Getenv(helperMarkerEnv) {
	case "exec":
		pid = os.Getpid()
	case "parent":
		pid = os.Getppid()
	case "inherited":
		pid = 1
	}
	if pid != 0 {
		os.Setenv(marker.Env, marker.Marker{V: 1, Build: devBuild, Mode: "rewrite", Why: "ok", Pid: pid, Schema: 1, Dir: config.DirHash()}.String())
	} else {
		os.Unsetenv(marker.Env)
	}
	cmd := exec.Command("/bin/sh", "-c", `sh "$0"; exit $?`, os.Getenv(helperLaunchEnv))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		return 125
	}
	return 0
}

// misbehave runs Run in this process with seams that write everywhere and then panic.
func misbehave() {
	macos := "/opt/test/claude-code/2.1.345/e2e7c90ab5e3/claude.app/Contents/MacOS"
	processTable = func() proc.Table {
		leak("process table")
		return proc.Map{
			hookPid: {Pid: hookPid, PPid: 400, Exe: hookExe},
			400:     {Pid: 400, PPid: 1, Exe: macos + "/claude"},
		}
	}
	selfPid = func() int { return hookPid }
	selfExe = func() (string, error) { return hookExe, nil }
	targetFor = func(exe string) (install.Target, bool) {
		return install.Target{Kind: install.KindDesktop, Key: "2.1.345-e2e7c90ab5e3", Exe: exe}, true
	}
	installedIn = func(install.Target) (install.Record, bool, bool) { return install.Record{}, false, false }
	installTo = func(t install.Target, self, seen string, out install.Writer) (string, error) {
		fmt.Fprintln(out, "install step output")
		leak("install")
		panic("install exploded")
	}
	Run(os.Stdin)
}

// leak writes through every route a careless dependency could take.
func leak(where string) {
	fmt.Println("LEAK fmt.Println", where)
	fmt.Fprintln(os.Stderr, "LEAK os.Stderr", where)
	syscall.Write(1, []byte("LEAK fd 1\n"))
	syscall.Write(2, []byte("LEAK fd 2\n"))
	println("LEAK runtime println") // the runtime writes this to fd 2 itself
	// A child that inherits fd 1 and fd 2 directly, as tools started by install do.
	if pid, err := syscall.ForkExec("/bin/sh", []string{"sh", "-c", "echo LEAK child; echo LEAK child >&2"},
		&syscall.ProcAttr{Files: []uintptr{0, 1, 2}}); err == nil {
		var ws syscall.WaitStatus
		syscall.Wait4(pid, &ws, 0, nil)
	}
}

// e2e is a fake home and config directory for child processes.
type e2e struct {
	t         *testing.T
	home, dir string
}

func newE2E(t *testing.T) *e2e {
	t.Helper()
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return &e2e{t: t, home: t.TempDir(), dir: t.TempDir()}
}

// env is this process's environment minus anything souffleur reads, pointed at the fake
// directories.
func (e *e2e) env(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "HOME" || strings.HasPrefix(k, "SOUFFLEUR_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, append([]string{"HOME=" + e.home, "SOUFFLEUR_DIR=" + e.dir}, extra...)...)
}

// standIn places a link to this test binary at path, to act as a CLI found there. A
// second call for the same path keeps the first link: macOS checks an executable it has
// not seen on its first run, which costs a few hundred milliseconds.
func (e *e2e) standIn(path string) {
	e.t.Helper()
	if fileExists(path) {
		return
	}
	self, err := os.Executable()
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if os.Link(self, path) == nil {
		return
	}
	b, err := os.ReadFile(self)
	if err == nil {
		err = os.WriteFile(path, b, 0o755)
	}
	if err != nil {
		e.t.Fatalf("place stand-in CLI at %s: %v", path, err)
	}
}

// launch writes a launch script that runs the built hook without redirecting anything,
// so the binary alone is responsible for staying quiet.
func (e *e2e) launch() string {
	e.t.Helper()
	p := filepath.Join(e.t.TempDir(), "launch.sh")
	if err := os.WriteFile(p, []byte("\"$"+helperBinEnv+"\" hook\nexit $?\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

type result struct {
	stdout, stderr string
	code           int
	wall           time.Duration
}

func (e *e2e) exec(path, stdin string, env []string, args ...string) result {
	e.t.Helper()
	cmd := exec.Command(path, args...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	res := result{stdout: stdout.String(), stderr: stderr.String(), wall: time.Since(start)}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		res.code = exit.ExitCode()
	case err != nil:
		e.t.Fatalf("run %s: %v", path, err)
	}
	return res
}

// viaCLI runs the built hook under a stand-in CLI at cliPath.
func (e *e2e) viaCLI(cliPath, markerMode string) result {
	e.t.Helper()
	e.standIn(cliPath)
	return e.exec(cliPath, hookInput(session), e.env(
		helperEnv+"=cli",
		helperBinEnv+"="+souffleurBin,
		helperLaunchEnv+"="+e.launch(),
		helperMarkerEnv+"="+markerMode,
	))
}

func (e *e2e) report(id string) (Report, bool) {
	w := &world{t: e.t, dir: e.dir}
	return w.report(id)
}

func quiet(t *testing.T, res result) {
	t.Helper()
	if res.stdout != "" || res.stderr != "" || res.code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and nothing written", res.code, res.stdout, res.stderr)
	}
}

func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func TestE2ETerminal(t *testing.T) {
	e := newE2E(t)
	cli := filepath.Join(e.home, ".local", "bin", "claude")
	quiet(t, e.viaCLI(cli, ""))
	r, ok := e.report(session)
	if !ok {
		t.Fatal("no report")
	}
	if r.Surface != SurfaceOther || r.Action != ActionNone || r.Marker.Present || !samePath(r.CLI, cli) {
		t.Fatalf("report %+v; want surface other, action none, no marker, cli %s", r, cli)
	}
}

// desktopCLIPath is where a stand-in CLI runs as Desktop's real CLI: the shim execs
// claude.real with argv[0] set to its path.
func (e *e2e) desktopCLIPath() string {
	return filepath.Join(e.home, "Library", "Application Support", "Claude", "claude-code",
		"2.1.345", "e2e7c90ab5e3", "claude.app", "Contents", "MacOS", "claude.real")
}

func TestE2EDesktopMarker(t *testing.T) {
	tests := []struct {
		mode               string
		present, wantValid bool
		state              string
	}{
		{"exec", true, true, marker.StateOurs},
		// The shim always execs, so a marker naming the CLI's parent was set for another
		// process.
		{"parent", true, false, marker.StateInherited},
		{"inherited", true, false, marker.StateInherited},
		{"", false, false, marker.StateNone},
	}
	for _, tt := range tests {
		t.Run("marker="+tt.mode, func(t *testing.T) {
			e := newE2E(t)
			cli := e.desktopCLIPath()
			quiet(t, e.viaCLI(cli, tt.mode))
			r, ok := e.report(session)
			if !ok {
				t.Fatal("no report")
			}
			// Every marker here carries the hook's own dir; without a marker there is no sameDir.
			sameDir := r.Marker.SameDir != nil && *r.Marker.SameDir
			if r.Marker.Present != tt.present || r.Marker.Valid != tt.wantValid || r.Marker.State != tt.state ||
				sameDir != tt.present || (r.Marker.SameDir == nil) != !tt.present || !samePath(r.CLI, cli) {
				t.Fatalf("marker %+v cli %q; want present %v valid %v state %s cli %s", r.Marker, r.CLI, tt.present, tt.wantValid, tt.state, cli)
			}
			// Classification belongs to the install package; expect whatever it says with the
			// child's HOME, under which Desktop's directory lies.
			t.Setenv("HOME", e.home)
			wantSurface, wantAction := SurfaceOther, ActionNone
			if tgt, ok := install.TargetForCLI(cli); ok {
				wantSurface = tgt.Kind
				if !tt.wantValid {
					wantAction = ActionNoConsent
				}
			}
			if r.Surface != wantSurface || r.Action != wantAction {
				t.Fatalf("surface %q action %q, want %q %q (step %q error %q)", r.Surface, r.Action, wantSurface, wantAction, r.Step, r.Error)
			}
		})
	}
}

// A new Desktop CLI version first runs from Desktop's fixed-path copy of it. The hook there has to
// see a Desktop CLI (the mod swaps the body only then) and lead to the version directory.
func TestE2EFixedCopy(t *testing.T) {
	const bundle = "claude.app/Contents"
	plist := func(root, text string) {
		p := filepath.Join(root, bundle, "Info.plist")
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, version string // version in the version directory's Info.plist
		key, problem  string
	}{
		{"of the installed version", "2.1.346", "2.1.346-e2e7c90ab5e3", ""},
		{"of a version that is gone", "2.1.345", "", "the version directory it was copied from is gone"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newE2E(t)
			support := filepath.Join(e.home, "Library", "Application Support", "Claude")
			installed := filepath.Join(support, "claude-code", tt.version, "e2e7c90ab5e3")
			fixed := filepath.Join(support, "claude-code-fixed", "a")
			e.standIn(filepath.Join(installed, bundle, "MacOS", "claude"))
			plist(installed, tt.version)
			plist(fixed, "2.1.346")
			cli := filepath.Join(fixed, bundle, "MacOS", "claude")
			quiet(t, e.viaCLI(cli, ""))
			r, ok := e.report(session)
			if !ok {
				t.Fatal("no report")
			}
			wantAction := ActionNoConsent
			if tt.key == "" {
				wantAction = ActionNone
			}
			if r.Surface != install.KindDesktop || r.Key != tt.key || r.Action != wantAction || !samePath(r.CLI, cli) ||
				!strings.Contains(r.Error, tt.problem) || (r.Error == "") != (tt.problem == "") {
				t.Fatalf("report %+v; want surface desktop, key %q, action %s, error %q", r, tt.key, wantAction, tt.problem)
			}
		})
	}
}

func TestE2EQuietWithoutWork(t *testing.T) {
	t.Run("not JSON", func(t *testing.T) {
		e := newE2E(t)
		quiet(t, e.exec(souffleurBin, "this is not json", e.env(), "hook"))
		if entries, _ := os.ReadDir(filepath.Join(e.dir, "state", "sessions")); len(entries) != 0 {
			t.Error("report written without a session id")
		}
	})
	t.Run("off", func(t *testing.T) {
		e := newE2E(t)
		os.WriteFile(filepath.Join(e.dir, "off"), nil, 0o644)
		os.WriteFile(filepath.Join(e.dir, "consent"), nil, 0o644)
		cli := e.desktopCLIPath()
		quiet(t, e.viaCLI(cli, ""))
		r, ok := e.report(session)
		if _, known := install.TargetForCLI(cli); known && (!ok || r.Action != ActionOff) {
			t.Fatalf("report %+v (written %v); want action off", r, ok)
		}
		if fileExists(strings.TrimSuffix(cli, ".real")+".staged") || fileExists(filepath.Join(e.dir, "state", "installs.jsonl")) {
			t.Fatal("an install ran while off")
		}
	})
	t.Run("empty stdin", func(t *testing.T) {
		e := newE2E(t)
		quiet(t, e.exec(souffleurBin, "", e.env(), "hook"))
	})
}

func TestE2ENothingEscapes(t *testing.T) {
	e := newE2E(t)
	os.WriteFile(filepath.Join(e.dir, "consent"), nil, 0o644)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quiet(t, e.exec(self, hookInput(session), e.env(helperEnv+"=misbehave")))
	r, ok := e.report(session)
	if !ok {
		t.Fatal("no report")
	}
	if r.Action != ActionFailed || r.Step != "install" || !strings.Contains(r.Error, "panic: install exploded") {
		t.Fatalf("report %+v; want a failed install step carrying the panic", r)
	}
}

// TestE2EOtherPathTiming checks that a session outside Desktop pays well under 50 ms:
// the report's own measurement under a terminal-like chain (two shells to walk), and the
// wall time of the whole process started directly.
func TestE2EOtherPathTiming(t *testing.T) {
	const budget = 50 * time.Millisecond
	e := newE2E(t)
	cli := filepath.Join(e.home, ".local", "bin", "claude")
	bestMS := int64(1 << 62)
	for range 5 {
		quiet(t, e.viaCLI(cli, ""))
		r, _ := e.report(session)
		if r.Surface != SurfaceOther {
			t.Fatalf("surface %q, want other", r.Surface)
		}
		bestMS = min(bestMS, r.MS)
	}
	bestWall := time.Hour
	for range 5 {
		res := e.exec(souffleurBin, hookInput(session), e.env(), "hook")
		quiet(t, res)
		bestWall = min(bestWall, res.wall)
	}
	t.Logf("other path: %d ms inside the hook, %v wall for the whole process", bestMS, bestWall)
	if time.Duration(bestMS)*time.Millisecond >= budget || bestWall >= budget {
		t.Fatalf("other path took %d ms inside the hook and %v wall; budget %v", bestMS, bestWall, budget)
	}
}

// TestE2EInstallRefusesSmallCLI is the hook driving the real install package with
// consent given, against a stand-in far smaller than a real CLI. Install must refuse it
// at its first check; the hook must report that with install's output and stay quiet.
// Everything it touches is under the test's temporary directories.
func TestE2EInstallRefusesSmallCLI(t *testing.T) {
	e := newE2E(t)
	cli := filepath.Join(e.home, "Library", "Application Support", "Claude", "claude-code",
		"2.1.345", "e2e7c90ab5e3", "claude.app", "Contents", "MacOS", "claude")
	t.Setenv("HOME", e.home) // Desktop's directory is under the child's HOME
	if _, ok := install.TargetForCLI(cli); !ok {
		t.Skip("install.TargetForCLI is still a stub")
	}
	os.WriteFile(filepath.Join(e.dir, "consent"), nil, 0o644)
	quiet(t, e.viaCLI(cli, ""))
	r, ok := e.report(session)
	if !ok {
		t.Fatal("no report")
	}
	if r.Surface != "desktop" || r.Action != ActionFailed || r.Step == "" || !strings.Contains(r.Error, "--- output ---") {
		t.Fatalf("report %+v; want a failed install step with install's output", r)
	}
	if fileExists(cli+".real") || fileExists(cli+".staged") {
		t.Fatal("install left files beside the stand-in")
	}
	t.Logf("install stopped at %q: %s", r.Step, strings.SplitN(r.Error, "\n", 2)[0])
}
