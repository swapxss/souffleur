package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

func TestMainInstallsAndRestoresEverything(t *testing.T) {
	home, _ := sandbox(t)
	a := fakeDesktop(t, home, "2.1.340", "aaaaaaaaaaaa")
	b := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	s := fakeSSH(t, home, "2.1.345-111111111111")
	before := map[string]map[string]string{}
	for _, tg := range []Target{a, b, s} {
		before[tg.Key] = snapshot(t, tg.Root)
	}
	self := fakeSelf(t, home)
	selfExe = func() (string, error) { return self, nil }

	var stdout, stderr bytes.Buffer
	if code := Main(OpInstall, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("install exit %d\n%s\n%s", code, stdout.String(), stderr.String())
	}
	for _, tg := range []Target{a, b, s} {
		if _, ok, _ := tg.Installed(); !ok {
			t.Errorf("%s not installed", tg.Key)
		}
	}

	stdout.Reset()
	write(t, config.Path("consent"), "", 0o644)
	if code := Main(OpUninstall, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("uninstall exit %d\n%s\n%s", code, stdout.String(), stderr.String())
	}
	for _, tg := range []Target{a, b, s} {
		sameTree(t, tg.Key, before[tg.Key], snapshot(t, tg.Root))
	}
	if !strings.Contains(stdout.String(), "installs the shim again") {
		t.Errorf("no consent note:\n%s", stdout.String())
	}

	stdout.Reset()
	if code := Main(OpUninstall, nil, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "nothing installed") {
		t.Errorf("second uninstall exit %d:\n%s", code, stdout.String())
	}
}

func TestMainPathForms(t *testing.T) {
	home, _ := sandbox(t)
	d := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	s := fakeSSH(t, home, "2.1.345-111111111111")
	macos := filepath.Dir(d.Exe)
	for _, p := range []string{macos, macos + "/", d.App, d.Root, d.Exe, d.realPath()} {
		got, err := resolveTarget(p)
		if err != nil || got != d {
			t.Errorf("resolveTarget(%s) = %+v, %v", p, got, err)
		}
	}
	if got, err := resolveTarget(s.Exe); err != nil || got != s {
		t.Errorf("resolveTarget(%s) = %+v, %v", s.Exe, got, err)
	}
	// Relative paths resolve against the working directory.
	t.Chdir(filepath.Dir(d.Root))
	if got, err := resolveTarget(filepath.Base(d.Root)); err != nil || got != d {
		t.Errorf("relative: %+v, %v", got, err)
	}

	for _, bad := range []string{home, s.Root, filepath.Join(home, "nope"), filepath.Join(s.Root, "absent")} {
		var stdout, stderr bytes.Buffer
		if code := Main(OpInstall, []string{bad}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "is not a Desktop CLI") {
			t.Errorf("install %s: exit %d, %s", bad, code, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := Main(OpInstall, []string{"a", "b"}, &stdout, &stderr); code != 2 {
		t.Errorf("two paths: exit %d", code)
	}
}

func TestMainInstallsOnlyTheGivenPath(t *testing.T) {
	home, _ := sandbox(t)
	a := fakeDesktop(t, home, "2.1.340", "aaaaaaaaaaaa")
	b := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	self := fakeSelf(t, home)
	selfExe = func() (string, error) { return self, nil }
	var stdout, stderr bytes.Buffer
	if code := Main(OpInstall, []string{b.App}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, ok, _ := a.Installed(); ok {
		t.Error("installed into a target that was not named")
	}
	if _, ok, _ := b.Installed(); !ok {
		t.Error("named target not installed")
	}
}

func TestMainNothingFound(t *testing.T) {
	sandbox(t)
	var stdout, stderr bytes.Buffer
	if code := Main(OpInstall, nil, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no Desktop CLI found") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}

func TestMainPermissionHint(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	self := fakeSelf(t, home)
	selfExe = func() (string, error) { return self, nil }
	tools.fail = func(name string, args []string) error {
		if name == cpTool {
			return errors.New(args[len(args)-1] + ": Operation not permitted")
		}
		return nil
	}
	var stdout, stderr bytes.Buffer
	if code := Main(OpInstall, []string{tg.App}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d", code)
	}
	hinted := strings.Contains(stderr.String(), "App Management")
	if hinted != (runtime.GOOS == "darwin") {
		t.Errorf("hint shown=%v on %s:\n%s", hinted, runtime.GOOS, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Operation not permitted") {
		t.Errorf("the tool's output is missing:\n%s", stderr.String())
	}
	if !permissionDenied(&os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EPERM}) {
		t.Error("EPERM from a rename is not seen as a permission refusal")
	}
	if permissionDenied(errors.New("no space left on device")) || permissionDenied(nil) {
		t.Error("an unrelated error is seen as a permission refusal")
	}
}

func TestStatusShowsTargetsAndNewestReports(t *testing.T) {
	home, _ := sandbox(t)
	a := fakeDesktop(t, home, "2.1.340", "aaaaaaaaaaaa")
	b := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	if _, err := Install(b, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	dir := config.Path("state", "sessions")
	base := time.Now().Add(-time.Hour)
	for i := range 7 {
		p := filepath.Join(dir, fmt.Sprintf("session-%d.json", i))
		write(t, p, fmt.Sprintf(`{"v":1,"at":"2026-12-14T05:00:0%dZ","source":"startup","surface":"desktop","key":%q,"action":"none",
			"marker":{"present":true,"valid":true,"build":"1.0.0+test","mode":"rewrite","why":"ok"}}`, i, b.Key), 0o644)
		os.Chtimes(p, base.Add(time.Duration(i)*time.Minute), base.Add(time.Duration(i)*time.Minute))
	}
	write(t, filepath.Join(dir, "session-9.json"), `{"source":"startup","surface":"desktop","key":"x","action":"failed","step":"seal","error":"codesign: boom","marker":{"present":false}}`, 0o644)

	var out bytes.Buffer
	if code := Status(&out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	s := out.String()
	for _, want := range []string{
		a.Key, "not installed",
		b.Key, "installed, layout resign, build 1.0.0+test (this binary's build)",
		"session-9", "failed at seal: codesign: boom", "did not start through a shim",
		"session-6", "session-5", "session-4", "session-3", "rewrite/ok, build 1.0.0+test",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("status lacks %q:\n%s", want, s)
		}
	}
	for _, old := range []string{"session-2", "session-1", "session-0"} {
		if strings.Contains(s, old) {
			t.Errorf("status shows %s, older than the 5 newest:\n%s", old, s)
		}
	}
}

func TestDoctor(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	ssh := fakeSSH(t, home, "2.1.345-111111111111")
	self := fakeSelf(t, home)
	for _, x := range []Target{tg, ssh} {
		if _, err := Install(x, self, nil); err != nil {
			t.Fatal(err)
		}
	}
	doc := func() (int, string) {
		var out bytes.Buffer
		code := Doctor(&out)
		return code, out.String()
	}
	if code, out := doc(); code != 0 || !strings.Contains(out, "no problems found") ||
		!strings.Contains(out, "codesign -v --deep --strict claude.app passes") ||
		!strings.Contains(out, "matches its manifest") ||
		!strings.Contains(out, "matches the original's sha256") {
		t.Fatalf("clean doctor exit %d:\n%s", code, out)
	}

	problems := []struct {
		name, want string
		make       func() func()
	}{
		{"bad signature", "a sealed resource is missing", func() func() {
			tools.fail = func(name string, args []string) error {
				if name == codesignTool && args[0] == "-v" {
					return errors.New("a sealed resource is missing or invalid")
				}
				return nil
			}
			return func() { tools.fail = nil }
		}},
		{"damaged backup", "does not match its manifest", func() func() {
			p := filepath.Join(backupApp(tg.Key), "Contents", "Info.plist")
			old := readFile(t, p)
			write(t, p, "tampered", 0o644)
			return func() { write(t, p, old, 0o644) }
		}},
		{"leftover", "leftover from an interrupted run", func() func() {
			write(t, tg.stagedPath(), "x", 0o755)
			return func() { os.Remove(tg.stagedPath()) }
		}},
		{"ssh leftover", "leftover from an interrupted run", func() func() {
			write(t, ssh.stagedPath()+realSuffix, "x", 0o755)
			return func() { os.Remove(ssh.stagedPath() + realSuffix) }
		}},
		{"build mismatch", "differs from this binary's", func() func() {
			build.Version = "9.9.9+other"
			return func() { build.Version = "1.0.0+test" }
		}},
		{"missing real", "is missing although", func() func() {
			os.Rename(ssh.realPath(), ssh.realPath()+".away")
			return func() { os.Rename(ssh.realPath()+".away", ssh.realPath()) }
		}},
		{"changed real", "the record says the original had", func() func() {
			old := readFile(t, ssh.realPath())
			write(t, ssh.realPath(), old+"x", 0o750)
			return func() { write(t, ssh.realPath(), old, 0o750) }
		}},
		{"no backup", "no backup in", func() func() {
			os.Rename(backupDir(tg.Key), backupDir(tg.Key)+".away")
			return func() { os.Rename(backupDir(tg.Key)+".away", backupDir(tg.Key)) }
		}},
		{"stale lock", "looks stuck", func() func() {
			unlock, err := lockTarget("some-key")
			if err != nil {
				t.Fatal(err)
			}
			staleLockAge = -time.Second
			return func() { unlock(); staleLockAge = time.Minute }
		}},
	}
	for _, p := range problems {
		undo := p.make()
		code, out := doc()
		undo()
		if code == 0 || !strings.Contains(out, "PROBLEM") || !strings.Contains(out, p.want) {
			t.Errorf("%s: exit %d, want a problem mentioning %q:\n%s", p.name, code, p.want, out)
		}
	}
	if code, out := doc(); code != 0 {
		t.Fatalf("doctor after undoing every problem exit %d:\n%s", code, out)
	}

	// A lock held right now is an install in progress: noted, and the target is left alone.
	unlock, err := lockTarget(tg.Key)
	if err != nil {
		t.Fatal(err)
	}
	write(t, tg.stagedPath(), "x", 0o755)
	code, out := doc()
	unlock()
	os.Remove(tg.stagedPath())
	if code != 0 || !strings.Contains(out, "an install is running") {
		t.Errorf("busy target: exit %d:\n%s", code, out)
	}
}
