package install

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/build"
)

var freshSteps = []string{"check", "backup", "entitlements", "stage-real", "stage-shim", "preflight", "swap", "seal", "record"}

func TestDesktopInstallThenUninstallRestoresTree(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	before := snapshot(t, tg.Root)
	original := readFile(t, tg.Exe)

	var out bytes.Buffer
	action, err := Install(tg, self, &out)
	if err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	for _, s := range freshSteps {
		if !strings.Contains(out.String(), "  "+s+" ") {
			t.Errorf("step %s not printed:\n%s", s, out.String())
		}
	}
	if got := readFile(t, tg.Exe); !strings.HasPrefix(got, readFile(t, self)) || !strings.HasSuffix(got, "#fake-signature") {
		t.Errorf("claude is not the signed shim: %q", got)
	}
	if got := readFile(t, tg.realPath()); !strings.HasPrefix(got, original) || !strings.HasSuffix(got, "#fake-signature") {
		t.Error("claude.real is not the signed original")
	}
	if fi, _ := os.Stat(tg.Exe); fi.Mode().Perm() != 0o755 {
		t.Errorf("shim mode %o, want 755", fi.Mode().Perm())
	}
	rec, ok, adopted := tg.Installed()
	if !ok || adopted || rec.Build != build.Version || rec.Layout != LayoutResign || rec.V != 1 || rec.InstalledAt == "" {
		t.Fatalf("Installed() = %+v, %v, %v", rec, ok, adopted)
	}
	if sum, _, _ := hashFile(filepath.Join(backupApp(tg.Key), "Contents", "MacOS", "claude")); sum != rec.Original.SHA256 {
		t.Errorf("record sha256 %s does not match the backed-up original %s", rec.Original.SHA256, sum)
	}
	sameTree(t, "backup", before, withRoot(snapshot(t, backupApp(tg.Key)), "claude.app"))
	if l := lastLog(t); l.Action != actionInstalled || l.Key != tg.Key || l.Layout != LayoutResign || l.Build != build.Version {
		t.Errorf("log line %+v", l)
	}

	out.Reset()
	if action, err := Install(tg, self, &out); err != nil || action != actionNone {
		t.Fatalf("second Install = %q, %v", action, err)
	}

	out.Reset()
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	sameTree(t, "after uninstall", before, snapshot(t, tg.Root))
	if exists(backupDir(tg.Key)) {
		t.Error("backup left behind after a verified restore")
	}
	if l := lastLog(t); l.Action != actionUninstalled || l.Op != "uninstall" {
		t.Errorf("log line %+v", l)
	}
	if n := len(logLines(t)); n != 2 {
		t.Errorf("installs.jsonl has %d lines, want 2 (install, uninstall)", n)
	}
}

// withRoot prefixes snapshot keys so a snapshot of claude.app compares with one of its root.
func withRoot(snap map[string]string, dir string) map[string]string {
	out := map[string]string{}
	for k, v := range snap {
		if k == "." {
			k = dir
		} else {
			k = filepath.Join(dir, k)
		}
		out[k] = v
	}
	out["."] = "dir 755"
	return out
}

func TestDesktopEveryStepFailingRollsBack(t *testing.T) {
	for _, s := range freshSteps {
		t.Run(s, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			self := fakeSelf(t, home)
			before := snapshot(t, tg.Root)
			stepHook = failHookAt(s)

			var out bytes.Buffer
			_, err := Install(tg, self, &out)
			if err == nil {
				t.Fatal("Install succeeded with a failing step")
			}
			if got := stepOf(t, err); got != s {
				t.Errorf("error names step %q, want %q: %v", got, s, err)
			}
			sameTree(t, "after rollback", before, snapshot(t, tg.Root))
			if exists(backupDir(tg.Key)) || exists(backupDir(tg.Key)+".partial") {
				t.Error("backup left behind after rollback")
			}
			if l := lastLog(t); l.Action != actionFailed || l.Step != s || !strings.Contains(l.Error, "injected") {
				t.Errorf("log line %+v", l)
			}
			if _, ok, adopted := tg.Installed(); ok || adopted {
				t.Error("target still looks installed")
			}
		})
	}
}

func TestDesktopToolFailuresCarryToolOutput(t *testing.T) {
	cases := []struct {
		name, step, want string
		fail             func(name string, args []string) error
		setup            func(*fakeTools)
	}{
		{
			name: "seal", step: "seal", want: "fake codesign: refused",
			fail: func(name string, args []string) error {
				if name == codesignTool && args[0] == "-f" && strings.HasSuffix(args[len(args)-1], "claude.app") {
					return errors.New("refused")
				}
				return nil
			},
		},
		{
			name: "verify", step: "seal", want: "a sealed resource is missing or invalid",
			fail: func(name string, args []string) error {
				if name == codesignTool && args[0] == "-v" {
					return errors.New("a sealed resource is missing or invalid")
				}
				return nil
			},
		},
		{
			name: "clone both ways", step: "backup", want: "fake cp: no space left",
			fail: func(name string, args []string) error {
				if name == cpTool && contains(args, "-R") {
					return errors.New("no space left")
				}
				return nil
			},
		},
		{
			name: "sign real", step: "stage-real", want: "fake codesign: bad entitlements",
			fail: func(name string, args []string) error {
				if name == codesignTool && args[0] == "-f" && strings.HasSuffix(args[len(args)-1], "claude.staged/claude.real") {
					return errors.New("bad entitlements")
				}
				return nil
			},
		},
		{
			name: "entitlements", step: "entitlements", want: "code object is not signed at all",
			fail: func(name string, args []string) error {
				if name == codesignTool && args[0] == "-d" {
					return errors.New("code object is not signed at all")
				}
				return nil
			},
		},
		{
			name: "preflight exit", step: "preflight", want: "fake claude: dyld: missing symbol",
			fail: func(name string, args []string) error {
				if strings.HasSuffix(name, "claude.staged/claude") {
					return errors.New("dyld: missing symbol")
				}
				return nil
			},
		},
		{
			name: "preflight no version", step: "preflight", want: "printed no version",
			setup: func(f *fakeTools) { f.version = "hello\n" },
		},
		{
			name: "preflight timeout", step: "preflight", want: "did not finish within",
			setup: func(f *fakeTools) { f.hang = true; preflightTimeout = 50 * time.Millisecond },
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home, tools := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			self := fakeSelf(t, home)
			before := snapshot(t, tg.Root)
			tools.fail = c.fail
			if c.setup != nil {
				c.setup(tools)
			}
			var out bytes.Buffer
			_, err := Install(tg, self, &out)
			if err == nil {
				t.Fatal("Install succeeded")
			}
			if got := stepOf(t, err); got != c.step {
				t.Errorf("step %q, want %q", got, c.step)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error lacks the tool's own output %q:\n%v", c.want, err)
			}
			if !strings.Contains(out.String(), c.want) {
				t.Errorf("printed steps lack %q:\n%s", c.want, out.String())
			}
			sameTree(t, "after rollback", before, snapshot(t, tg.Root))
		})
	}
}

// macOS refuses the first launch of a notarized bundle that holds files its signature does not
// list, with a dialog. So until the swap the bundle stays as Desktop left it, and nothing is
// launched from inside it.
func TestBundleUntouchedUntilTheSwap(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	for _, op := range []string{"install", "upgrade"} {
		before := snapshot(t, tg.App)
		var checked []string
		stepHook = func(step string) error {
			switch step {
			case "swap", "seal", "record":
			default:
				checked = append(checked, step)
				sameTree(t, op+", after "+step, before, snapshot(t, tg.App))
			}
			return nil
		}
		launched := 0
		tools.onShim = func(path string) error {
			launched++
			if strings.HasPrefix(path, tg.App+"/") {
				t.Errorf("%s: the preflight ran %s, inside the bundle", op, path)
			}
			if !isRegular(filepath.Join(filepath.Dir(path), "claude.real")) {
				t.Errorf("%s: no claude.real beside %s", op, path)
			}
			return nil
		}
		if _, err := Install(tg, self, nil); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		stepHook = nil
		if launched != 1 || !contains(checked, "preflight") {
			t.Errorf("%s: %d launches, checked after %v", op, launched, checked)
		}
		if _, ok, _ := tg.Installed(); !ok || exists(tg.stageDir()) {
			t.Errorf("%s: installed %v, stage directory left %v", op, ok, exists(tg.stageDir()))
		}
		build.Version = "2.0.0+next"
	}
}

func TestDesktopCheckRefusesWhatIsNotAnOriginal(t *testing.T) {
	cases := map[string]func(t *testing.T, tg Target){
		"too small":    func(t *testing.T, tg Target) { write(t, tg.Exe, machO(10, ""), 0o755) },
		"not Mach-O":   func(t *testing.T, tg Target) { write(t, tg.Exe, strings.Repeat("#", 5000), 0o755) },
		"missing":      func(t *testing.T, tg Target) { os.Remove(tg.Exe) },
		"is a symlink": func(t *testing.T, tg Target) { os.Remove(tg.Exe); os.Symlink("/bin/sh", tg.Exe) },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			breakIt(t, tg)
			before := snapshot(t, tg.Root)
			_, err := Install(tg, fakeSelf(t, home), nil)
			if err == nil || stepOf(t, err) != "check" {
				t.Fatalf("Install = %v, want a check failure", err)
			}
			sameTree(t, "after refusal", before, snapshot(t, tg.Root))
		})
	}
}

func TestDesktopCheckRemovesLeftovers(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	before := snapshot(t, tg.Root)
	write(t, tg.stagedPath(), "half a shim", 0o755)
	write(t, tg.realStagedPath(), "half a copy", 0o755)
	// Builds up to 0.1.0+ba04be6 staged inside the bundle.
	write(t, tg.Exe+".staged", "half a shim", 0o755)
	write(t, tg.Exe+".real.staged", "half a copy", 0o755)
	var out bytes.Buffer
	if _, err := Install(tg, fakeSelf(t, home), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "removed leftover claude.real.staged, claude.staged, claude.staged; ") {
		t.Errorf("leftovers not reported:\n%s", out.String())
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall", before, snapshot(t, tg.Root))
}

func TestDesktopUpgrade(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	first, _, _ := tg.Installed()
	realBefore := readFile(t, tg.realPath())
	backupBefore := snapshot(t, backupDir(tg.Key))

	build.Version = "2.0.0+next"
	write(t, self, "#!/fake/shim v2\n", 0o755)
	var out bytes.Buffer
	action, err := Install(tg, self, &out)
	if err != nil || action != actionUpgraded {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	for _, skipped := range []string{"backup", "stage-real"} {
		if strings.Contains(out.String(), "  "+skipped+" ") {
			t.Errorf("upgrade ran %s:\n%s", skipped, out.String())
		}
	}
	rec, ok, _ := tg.Installed()
	if !ok || rec.Build != "2.0.0+next" || rec.Layout != LayoutResign || rec.Original.SHA256 != first.Original.SHA256 {
		t.Errorf("record after upgrade %+v (before %+v)", rec, first)
	}
	if !strings.HasPrefix(readFile(t, tg.Exe), "#!/fake/shim v2\n") {
		t.Error("shim not replaced")
	}
	if readFile(t, tg.realPath()) != realBefore {
		t.Error("upgrade touched claude.real")
	}
	sameTree(t, "backup after upgrade", backupBefore, snapshot(t, backupDir(tg.Key)))
	if l := lastLog(t); l.Op != "upgrade" || l.Action != actionUpgraded {
		t.Errorf("log line %+v", l)
	}

	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))
}

func TestDesktopUpgradeStepFailures(t *testing.T) {
	// Before the swap the installed shim is untouched and stays; from the swap on it is gone,
	// so rollback goes back to the original CLI.
	keeps := map[string]bool{"check": true, "entitlements": true, "stage-shim": true, "preflight": true}
	for _, s := range []string{"check", "entitlements", "stage-shim", "preflight", "swap", "seal", "record"} {
		t.Run(s, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			self := fakeSelf(t, home)
			pristine := snapshot(t, tg.Root)
			if _, err := Install(tg, self, nil); err != nil {
				t.Fatal(err)
			}
			installed := snapshot(t, tg.Root)

			build.Version = "2.0.0+next"
			stepHook = failHookAt(s)
			_, err := Install(tg, self, nil)
			if err == nil || stepOf(t, err) != s {
				t.Fatalf("Install = %v, want a failure at %s", err, s)
			}
			if keeps[s] {
				sameTree(t, "after rollback", installed, snapshot(t, tg.Root))
				return
			}
			sameTree(t, "after rollback", pristine, snapshot(t, tg.Root))
			if exists(backupDir(tg.Key)) {
				t.Error("backup kept after restoring the original")
			}
		})
	}
}

func TestDesktopAdoptEarlierInstall(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	// What the earlier shell installer left: the original re-signed as claude.real and a
	// small shim in its place, with no record and no backup.
	if err := os.Rename(tg.Exe, tg.realPath()); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, "#!/old/shim\n", 0o755)
	realBefore := readFile(t, tg.realPath())

	if _, ok, adopted := tg.Installed(); ok || !adopted {
		t.Fatalf("Installed() ok=%v adopted=%v, want adopted", ok, adopted)
	}
	var out bytes.Buffer
	action, err := Install(tg, fakeSelf(t, home), &out)
	if err != nil || action != actionUpgraded {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	rec, ok, _ := tg.Installed()
	if !ok || rec.Layout != LayoutResignAdopted || rec.Original.SHA256 != "" {
		t.Errorf("record %+v", rec)
	}
	if readFile(t, tg.realPath()) != realBefore {
		t.Error("adopting touched claude.real")
	}
	if exists(backupDir(tg.Key)) {
		t.Error("adopting made a backup of a tree that is not the original")
	}

	out.Reset()
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	if readFile(t, tg.Exe) != realBefore {
		t.Error("claude is not the former claude.real")
	}
	if exists(tg.realPath()) || exists(tg.recordPath()) {
		t.Error("claude.real or the record is still there")
	}
	if !strings.Contains(out.String(), "not byte-identical") {
		t.Errorf("uninstall did not say the result is not byte-identical:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "  seal ") {
		t.Errorf("uninstall did not re-seal:\n%s", out.String())
	}
}

func TestDesktopUnfinishedInstallIsRecovered(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	// As if the process died just before writing the record.
	os.Remove(tg.recordPath())

	var out bytes.Buffer
	action, err := Install(tg, self, &out)
	if err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	if !strings.Contains(out.String(), "unfinished install") {
		t.Errorf("recovery not reported:\n%s", out.String())
	}
	if rec, _, _ := tg.Installed(); rec.Layout != LayoutResign {
		t.Errorf("layout %q, want %q", rec.Layout, LayoutResign)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))

	// The same state, but uninstall finds it first.
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(tg.recordPath())
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall of an unfinished install", pristine, snapshot(t, tg.Root))
}

func TestDesktopUninstallWithoutBackupMovesBack(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(backupDir(tg.Key))
	realBefore := readFile(t, tg.realPath())
	var out bytes.Buffer
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "no usable backup") || readFile(t, tg.Exe) != realBefore || exists(tg.recordPath()) {
		t.Errorf("fallback did not move claude.real back:\n%s", out.String())
	}
}

// A backup that no longer matches its manifest cannot give Desktop's bytes back, but it
// must not block uninstall either: claude.real is there, so the CLI is moved back.
func TestDesktopUninstallWithDamagedBackupMovesBack(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	realBefore := readFile(t, tg.realPath())
	write(t, filepath.Join(backupApp(tg.Key), "Contents", "Info.plist"), "tampered", 0o644)
	var out bytes.Buffer
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall = %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "does not match its manifest") || !strings.Contains(out.String(), backupDir(tg.Key)) {
		t.Errorf("the fallback did not name the damaged backup:\n%s", out.String())
	}
	if readFile(t, tg.Exe) != realBefore || exists(tg.realPath()) || exists(tg.recordPath()) {
		t.Errorf("claude.real was not moved back:\n%s", out.String())
	}
}

func TestUninstallNothingInstalled(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	before := snapshot(t, tg.Root)
	var out bytes.Buffer
	if err := Uninstall(tg, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "nothing installed") {
		t.Errorf("output:\n%s", out.String())
	}
	sameTree(t, "untouched", before, snapshot(t, tg.Root))
	if len(logLines(t)) != 0 {
		t.Error("a no-op was logged")
	}
}

func TestDesktopRecordWithoutRealCLIIsNotHealthy(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	// Without claude.real the shim would start as the manager and Desktop would get usage
	// text instead of a CLI, so the same build must not count as "nothing to do".
	os.Remove(tg.realPath())
	_, err := Install(tg, self, nil)
	if err == nil || stepOf(t, err) != "check" || !strings.Contains(err.Error(), "run souffleur uninstall") {
		t.Fatalf("Install = %v, want a check failure pointing at uninstall", err)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))
}

func TestDesktopAdoptFailingAfterSwapMovesBack(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if err := os.Rename(tg.Exe, tg.realPath()); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, "#!/old/shim\n", 0o755)
	realBefore := readFile(t, tg.realPath())

	stepHook = failHookAt("record")
	var out bytes.Buffer
	_, err := Install(tg, fakeSelf(t, home), &out)
	if err == nil || stepOf(t, err) != "record" {
		t.Fatalf("Install = %v\n%s", err, out.String())
	}
	// With no backup and the earlier shim overwritten, the known good state is the original.
	if readFile(t, tg.Exe) != realBefore || exists(tg.realPath()) || exists(tg.recordPath()) {
		t.Errorf("not moved back to the original:\n%s", out.String())
	}
	for _, want := range []string{"rollback     moved claude.real back to claude", "rollback     claude.app signed", "rollback     the original CLI is back"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("rollback did not report %q:\n%s", want, out.String())
		}
	}

	// Before the swap the earlier shim stays as it was.
	home2, _ := sandbox(t)
	tg2 := fakeDesktop(t, home2, "9.9.9", "abcdef012345")
	os.Rename(tg2.Exe, tg2.realPath())
	write(t, tg2.Exe, "#!/old/shim\n", 0o755)
	before := snapshot(t, tg2.Root)
	stepHook = failHookAt("preflight")
	if _, err := Install(tg2, fakeSelf(t, home2), nil); err == nil {
		t.Fatal("Install succeeded")
	}
	sameTree(t, "after a failure before the swap", before, snapshot(t, tg2.Root))
}

func TestInstallChecksTheBinaryFirst(t *testing.T) {
	home, tools := sandbox(t)
	d := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	s := fakeSSH(t, home, "2.1.345-0123456789ab")
	for _, tg := range []Target{d, s} {
		before := snapshot(t, tg.Root)
		_, err := Install(tg, filepath.Join(home, "missing"), nil)
		if err == nil || stepOf(t, err) != "check" || !strings.Contains(err.Error(), "is not a regular file") {
			t.Errorf("%s: Install = %v, want a check failure", tg.Kind, err)
		}
		sameTree(t, tg.Kind, before, snapshot(t, tg.Root))
	}
	if strings.Contains(tools.callLog(), cpTool) {
		t.Error("something was copied before the check failed")
	}
}

// Desktop putting its bundle back (the original claude, no claude.real) under our record
// must read as not installed, so the hook heals it instead of calling every later session
// a prewarmed spare. Install then starts over and replaces the stale record.
func TestDesktopRestoredBundleUnderStaleRecordReinstalls(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	putBackOriginal(t, tg) // what a bundle restore leaves: original files, record still there
	if !exists(tg.recordPath()) {
		t.Fatal("the test needs the record to survive the restore")
	}
	if _, ok, adopted := tg.Installed(); ok || adopted {
		t.Fatalf("Installed() = ok %v, adopted %v; want neither for a stale record", ok, adopted)
	}
	action, err := Install(tg, self, nil)
	if err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v; want a fresh install", action, err)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after reinstall and uninstall", pristine, snapshot(t, tg.Root))
}

// Uninstall over a stale record has nothing to restore but must not leave the record.
func TestDesktopUninstallDropsStaleRecord(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	putBackOriginal(t, tg)
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall over a stale record", pristine, snapshot(t, tg.Root))
}

// A backup outlives its version directory only until the next prune: the clone would
// otherwise keep a whole CLI's blocks after Desktop deletes the original.
func TestPruneBackupsRemovesOnlyOrphans(t *testing.T) {
	home, _ := sandbox(t)
	gone := fakeDesktop(t, home, "9.9.8", "aaaaaaaaaaaa")
	kept := fakeDesktop(t, home, "9.9.9", "bbbbbbbbbbbb")
	self := fakeSelf(t, home)
	for _, tg := range []Target{gone, kept} {
		if _, err := Install(tg, self, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Dir(gone.Root)); err != nil { // Desktop deleting an old version
		t.Fatal(err)
	}
	if got := PruneBackups(); len(got) != 1 || got[0] != gone.Key {
		t.Fatalf("PruneBackups() = %v, want [%s]", got, gone.Key)
	}
	if !hasBackup(kept.Key) || hasBackup(gone.Key) {
		t.Fatalf("backups after prune: kept %v, gone %v", hasBackup(kept.Key), hasBackup(gone.Key))
	}
	if got := PruneBackups(); len(got) != 0 {
		t.Fatalf("second PruneBackups() = %v, want nothing", got)
	}
}
