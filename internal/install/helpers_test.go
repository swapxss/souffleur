package install

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/build"
)

// fakeTools stands in for cp, codesign and the staged shim. Signing changes bytes the way
// the real codesign does, so a rollback that forgets a file shows up as a difference.
type fakeTools struct {
	mu      sync.Mutex
	fail    func(name string, args []string) error
	version string        // what a staged shim prints for --version
	hang    bool          // the staged shim never exits
	delay   time.Duration // added to every codesign call, to widen races
	calls   []string
	onShim  func(path string) error // runs when the staged shim is started
}

func (f *fakeTools) run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, commandLine(name, args))
	fail, hang, delay, version, onShim := f.fail, f.hang, f.delay, f.version, f.onShim
	f.mu.Unlock()
	if fail != nil {
		if err := fail(name, args); err != nil {
			return nil, []byte("fake " + filepath.Base(name) + ": " + err.Error()), errors.New("exit status 1")
		}
	}
	switch {
	case name == cpTool:
		return nil, nil, fakeCp(args)
	case name == codesignTool:
		time.Sleep(delay)
		return fakeCodesign(args)
	case strings.Contains(name, stagedSuffix) && len(args) == 1 && args[0] == "--version":
		if onShim != nil {
			if err := onShim(name); err != nil {
				return nil, []byte(err.Error()), errors.New("exit status 1")
			}
		}
		if hang {
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		return []byte(version), nil, nil
	}
	return nil, nil, fmt.Errorf("fake: unexpected command %s", commandLine(name, args))
}

func (f *fakeTools) callLog() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func fakeCp(args []string) error {
	recursive := false
	var paths []string
	for _, a := range args {
		switch a {
		case "-c", "-p":
		case "-R":
			recursive = true
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) != 2 {
		return fmt.Errorf("fake cp: want src and dst, got %q", args)
	}
	src, dst := paths[0], paths[1]
	if !recursive {
		return copyOne(src, dst)
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		return copyOne(p, filepath.Join(dst, rel))
	})
}

func copyOne(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case fi.IsDir():
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		return os.Chmod(dst, fi.Mode().Perm())
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	os.Remove(dst)
	if err := os.WriteFile(dst, b, fi.Mode().Perm()); err != nil {
		return err
	}
	return os.Chmod(dst, fi.Mode().Perm())
}

const fakeEntitlements = `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>com.apple.security.cs.allow-jit</key><true/></dict></plist>`

// fakeTeam is the team identifier the fake codesign reports for a file it did not sign
// itself, which is how the stand-in originals look like Desktop's developer-signed CLI.
const fakeTeam = "FAKETEAM01"

func fakeCodesign(args []string) ([]byte, []byte, error) {
	path := args[len(args)-1]
	switch args[0] {
	case "-dv":
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, []byte(path + ": No such file or directory"), errors.New("exit status 1")
		}
		report := "Executable=" + path + "\nIdentifier=claude\nFormat=Mach-O thin (arm64)\n"
		if strings.Contains(string(b), "#fake-signature") {
			report += "CodeDirectory v=20500 flags=0x10002(adhoc,runtime)\nSignature=adhoc\nTeamIdentifier=not set\n"
		} else {
			report += "Authority=Developer ID Application: Example (" + fakeTeam + ")\nTeamIdentifier=" + fakeTeam + "\n"
		}
		return nil, []byte(report), nil
	case "-d":
		if _, err := os.Stat(path); err != nil {
			return nil, []byte(path + ": No such file or directory"), errors.New("exit status 1")
		}
		return []byte(fakeEntitlements), []byte("Executable=" + path), nil
	case "-v":
		return nil, []byte(path + ": valid on disk"), nil
	case "-f":
		fi, err := os.Stat(path)
		if err != nil {
			return nil, []byte(path + ": No such file or directory"), errors.New("exit status 1")
		}
		if fi.IsDir() {
			sig := filepath.Join(path, "Contents", "_CodeSignature", "CodeResources")
			os.MkdirAll(filepath.Dir(sig), 0o755)
			return nil, nil, os.WriteFile(sig, []byte("sealed "+time.Now().String()), 0o644)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return nil, nil, err
		}
		defer f.Close()
		_, err = f.WriteString("\n#fake-signature")
		return nil, nil, err
	}
	return nil, nil, fmt.Errorf("fake codesign: unexpected %q", args)
}

// sandbox points HOME and the config directory into a temporary directory and swaps in the
// fake tools. Every package knob is restored afterwards.
func sandbox(t *testing.T) (home string, tools *fakeTools) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SOUFFLEUR_DIR", filepath.Join(home, "souffleur"))

	savedRun, savedMin, savedPre, savedWait := runTool, minOriginalSize, preflightTimeout, lockWait
	savedHook, savedDesk, savedSSH, savedBuild := stepHook, scanDesktop, scanSSH, build.Version
	savedSelf, savedStale := selfExe, staleLockAge
	savedTeam, savedDeadline, savedTool, savedGrace := requireTeamSignature, Deadline, toolTimeout, rollbackGrace
	savedDesktopRoot, savedSSHRoot := desktopRoot, sshRoot
	t.Cleanup(func() {
		runTool, minOriginalSize, preflightTimeout, lockWait = savedRun, savedMin, savedPre, savedWait
		stepHook, scanDesktop, scanSSH, build.Version = savedHook, savedDesk, savedSSH, savedBuild
		selfExe, staleLockAge = savedSelf, savedStale
		requireTeamSignature, Deadline, toolTimeout, rollbackGrace = savedTeam, savedDeadline, savedTool, savedGrace
		desktopRoot, sshRoot = savedDesktopRoot, savedSSHRoot
	})

	tools = &fakeTools{version: "1.2.3 (fake CLI)\n"}
	runTool = tools.run
	minOriginalSize = 1024
	scanDesktop, scanSSH = true, true
	build.Version = "1.0.0+test"
	stepHook = nil
	requireTeamSignature = true // the fake codesign reports a team for every file it did not sign
	Deadline = time.Time{}
	return home, tools
}

// fakeDesktop builds a version directory like Desktop's, with a symlink and a sealed
// signature so restore has every kind of entry to deal with.
func fakeDesktop(t *testing.T, home, version, hash string) Target {
	t.Helper()
	exe := fakeBundle(t, filepath.Join(home, "Library", "Application Support", "Claude", "claude-code"), version, hash)
	tg, ok := TargetForCLI(exe)
	if !ok {
		t.Fatalf("fixture is not a target: %s", exe)
	}
	return tg
}

// fakeBundle builds <cc>/<version>/<hash>/claude.app and returns the path of its claude.
func fakeBundle(t *testing.T, cc, version, hash string) string {
	t.Helper()
	app := filepath.Join(cc, version, hash, "claude.app")
	write(t, filepath.Join(app, "Contents", "Info.plist"), "<plist>fake bundle "+version+"</plist>", 0o644)
	write(t, filepath.Join(app, "Contents", "MacOS", "claude"), machO(4096, version+" "+hash), 0o755)
	write(t, filepath.Join(app, "Contents", "_CodeSignature", "CodeResources"), "original seal", 0o644)
	write(t, filepath.Join(app, "Contents", "Resources", "data.bin"), "resource", 0o600)
	if err := os.Symlink("data.bin", filepath.Join(app, "Contents", "Resources", "current")); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(app, "Contents", "MacOS", "claude")
}

// fakeSSH builds one file in the SSH host directory.
func fakeSSH(t *testing.T, home, name string) Target {
	t.Helper()
	p := filepath.Join(home, ".claude", "remote", "ccd-cli", name)
	write(t, p, "\x7fELF"+strings.Repeat("e", 4096), 0o750)
	tg, ok := TargetForCLI(p)
	if !ok {
		t.Fatalf("fixture is not a target: %s", p)
	}
	return tg
}

func machO(size int, salt string) string {
	return "\xcf\xfa\xed\xfe" + salt + strings.Repeat("m", size)
}

// fakeSelf is the binary install copies in as the shim.
func fakeSelf(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(home, "bin", "souffleur")
	write(t, p, "#!/fake/shim\n", 0o755)
	return p
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// snapshot records every path under root with its type, mode and content hash. It is
// written independently of scanTree so the tests do not check the code with itself.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			snap[rel] = "symlink " + target
		case fi.IsDir():
			snap[rel] = fmt.Sprintf("dir %o", fi.Mode().Perm())
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			snap[rel] = fmt.Sprintf("file %o %s", fi.Mode().Perm(), hex.EncodeToString(sum[:]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func sameTree(t *testing.T, what string, want, got map[string]string) {
	t.Helper()
	for k, w := range want {
		if g, ok := got[k]; !ok {
			t.Errorf("%s: %s is missing", what, k)
		} else if g != w {
			t.Errorf("%s: %s is %q, want %q", what, k, g, w)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: %s should not be there (%s)", what, k, got[k])
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func logLines(t *testing.T) []logLine {
	t.Helper()
	f, err := os.Open(installsLog())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []logLine
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l logLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("installs.jsonl: %v: %s", err, sc.Text())
		}
		out = append(out, l)
	}
	return out
}

func lastLog(t *testing.T) logLine {
	t.Helper()
	lines := logLines(t)
	if len(lines) == 0 {
		t.Fatal("installs.jsonl is empty")
	}
	return lines[len(lines)-1]
}

func failHookAt(step string) func(string) error {
	return func(s string) error {
		if s == step {
			return errors.New("injected failure after " + step)
		}
		return nil
	}
}

// backupApp is the copy of claude.app in this config directory's backup of key.
func backupApp(key string) string { return filepath.Join(backupDir(key), "claude.app") }

// hasBackup reports whether this config directory holds a backup of key whose manifest
// loads.
func hasBackup(key string) bool {
	_, err := loadManifestAt(backupDir(key), key)
	return err == nil
}

// putBackOriginal restores the bundle from its backup and leaves the record, the state
// Desktop restoring its bundle under our record leaves.
func putBackOriginal(t *testing.T, tg Target) {
	t.Helper()
	m, err := loadManifestAt(backupDir(tg.Key), tg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := restoreTree(context.Background(), tg.App, &backup{dir: backupDir(tg.Key), m: m}); err != nil {
		t.Fatal(err)
	}
}

// adHocSign signs path the way the fake codesign does: the bytes change and codesign -dv
// then reports no team.
func adHocSign(t *testing.T, path string) {
	t.Helper()
	if _, _, err := fakeCodesign([]string{"-f", "-s", "-", "--options", "runtime", "--entitlements", "x", path}); err != nil {
		t.Fatal(err)
	}
}

// killAfter stands in for the process being killed right after step: the panic skips the
// rollback the way a kill would, while deferred unlocks run the way the kernel drops a
// dead process's flock.
func killAfter(step string) func(string) error {
	return func(s string) error {
		if s == step {
			panic("killed after " + step)
		}
		return nil
	}
}

func mustPanic(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("the simulated kill did not happen")
		}
	}()
	f()
}

func stepOf(t *testing.T, err error) string {
	t.Helper()
	var se *StepError
	if !errors.As(err, &se) {
		t.Fatalf("error %v (%T) is not a *StepError", err, err)
	}
	return se.Step
}
