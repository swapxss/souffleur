package install

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/build"
)

// Regression tests for the review of the install package. Each names what it covers.

// install#0: something put the original claude back but left claude.real and the record
// (Desktop repairing one file, an interrupted uninstall or rollback). That must not read as
// installed, or the hook calls every later session a spare and install says "already
// installed" while nothing rewrites anything.
func TestOriginalBackUnderRecordIsRecovered(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	original := readFile(t, tg.Exe)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, original, 0o755)

	if _, ok, adopted := tg.Installed(); ok || adopted {
		t.Fatalf("Installed() = ok %v, adopted %v with the original claude in place", ok, adopted)
	}
	var doc bytes.Buffer
	if code := Doctor(&doc); code == 0 || !strings.Contains(doc.String(), "not in effect") {
		t.Errorf("doctor exit %d, want the shim reported as not in effect:\n%s", code, doc.String())
	}
	var st bytes.Buffer
	Status(&st)
	if !strings.Contains(st.String(), "souffleur install recovers it") {
		t.Errorf("status:\n%s", st.String())
	}
	var out bytes.Buffer
	action, err := Install(tg, self, &out)
	if err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	if !strings.Contains(out.String(), "the original CLI is back under a stale record") {
		t.Errorf("recovery not reported:\n%s", out.String())
	}
	if !strings.HasPrefix(readFile(t, tg.Exe), readFile(t, self)) {
		t.Error("the shim is not in place after the recovery")
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after recovery and uninstall", pristine, snapshot(t, tg.Root))
}

// install#0, SSH: Desktop uploads F again over the shim.
func TestSSHOriginalBackUnderRecordIsRecovered(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeSSH(t, home, "2.1.345-0123456789ab")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	original := readFile(t, tg.Exe)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, original, 0o750)
	var out bytes.Buffer
	action, err := Install(tg, self, &out)
	if err != nil || action != actionInstalled || readFile(t, tg.Exe) != readFile(t, self) {
		t.Fatalf("Install = %q, %v; F is the shim: %v\n%s", action, err, readFile(t, tg.Exe) == readFile(t, self), out.String())
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after recovery and uninstall", pristine, snapshot(t, tg.Root))

	// Uninstall finds the same state first: F is the CLI already, the rest goes.
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, original, 0o750)
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall of a put-back file", pristine, snapshot(t, tg.Root))
}

// install#0 without a simulated kill: an upgrade fails at seal and its rollback fails after
// claude is already the original. The leftover state must be recoverable by the next
// install of either build.
func TestUpgradeDoubleFailureIsRecovered(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	build.Version = "2.0.0+test"
	tools.fail = func(name string, args []string) error {
		if name == codesignTool && args[0] == "-f" && args[len(args)-1] == tg.App {
			return errors.New("seal refused")
		}
		if name == cpTool && strings.HasSuffix(args[len(args)-1], "CodeResources.restore.staged") {
			return errors.New("disk full")
		}
		return nil
	}
	if _, err := Install(tg, self, nil); err == nil || !strings.Contains(err.Error(), "rollback failed") {
		t.Fatalf("upgrade = %v, want a failure whose rollback failed too", err)
	}
	tools.fail = nil
	if _, ok, _ := tg.Installed(); ok {
		t.Fatal("the original claude beside claude.real and the record reads as installed")
	}
	if action, err := Install(tg, self, nil); err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v", action, err)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after recovery and uninstall", pristine, snapshot(t, tg.Root))
}

// install#0: a run killed at any point of an install, an upgrade or an uninstall leaves a
// state the next install recovers, and the uninstall after it is byte for byte.
func TestKillAtAnyStepIsRecovered(t *testing.T) {
	for _, s := range freshSteps {
		t.Run("install/"+s, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			self := fakeSelf(t, home)
			pristine := snapshot(t, tg.Root)
			stepHook = killAfter(s)
			mustPanic(t, func() { Install(tg, self, nil) })
			stepHook = nil
			reinstallAndCompare(t, tg, self, pristine)
		})
	}
	for _, s := range []string{"check", "entitlements", "stage-shim", "preflight", "swap", "seal", "record"} {
		t.Run("upgrade/"+s, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			self := fakeSelf(t, home)
			pristine := snapshot(t, tg.Root)
			if _, err := Install(tg, self, nil); err != nil {
				t.Fatal(err)
			}
			build.Version = "2.0.0+test"
			stepHook = killAfter(s)
			mustPanic(t, func() { Install(tg, self, nil) })
			stepHook = nil
			reinstallAndCompare(t, tg, self, pristine)
		})
	}
	t.Run("uninstall/restore", func(t *testing.T) {
		home, tools := sandbox(t)
		tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
		self := fakeSelf(t, home)
		pristine := snapshot(t, tg.Root)
		original := readFile(t, tg.Exe)
		if _, err := Install(tg, self, nil); err != nil {
			t.Fatal(err)
		}
		// Killed while cloning the seal back, after claude itself was restored.
		tools.fail = func(name string, args []string) error {
			if name == cpTool && strings.HasSuffix(args[len(args)-1], "CodeResources.restore.staged") {
				panic("killed")
			}
			return nil
		}
		mustPanic(t, func() { Uninstall(tg, nil) })
		tools.fail = nil
		if readFile(t, tg.Exe) != original || !exists(tg.realPath()) || !exists(tg.recordPath()) {
			t.Fatal("the kill did not leave the original claude beside claude.real and the record")
		}
		reinstallAndCompare(t, tg, self, pristine)
	})
}

func reinstallAndCompare(t *testing.T, tg Target, self string, pristine map[string]string) {
	t.Helper()
	var out bytes.Buffer
	if _, err := Install(tg, self, &out); err != nil {
		t.Fatalf("Install after the kill: %v\n%s", err, out.String())
	}
	if _, ok, _ := tg.Installed(); !ok {
		t.Fatalf("not installed after Install:\n%s", out.String())
	}
	if !strings.HasPrefix(readFile(t, tg.Exe), readFile(t, self)) {
		t.Fatalf("claude is not the shim:\n%s", out.String())
	}
	out.Reset()
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	sameTree(t, "after the kill, install and uninstall", pristine, snapshot(t, tg.Root))
}

// install#1: an earlier tool's restore over our install (claude.real moved back, the
// bundle re-signed ad hoc, our record left behind). The fresh install that follows must
// keep the verified backup of Desktop's original and restore from it, never back up the
// re-signed bundle in its place.
func TestFreshInstallKeepsVerifiedBackupOfOriginal(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	backupBefore := snapshot(t, backupDir(tg.Key))
	if err := os.Rename(tg.realPath(), tg.Exe); err != nil {
		t.Fatal(err)
	}
	adHocSign(t, tg.App)

	var out bytes.Buffer
	if action, err := Install(tg, self, &out); err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	for _, want := range []string{"restored", "kept the verified backup"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	sameTree(t, "the backup", backupBefore, snapshot(t, backupDir(tg.Key)))
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "Desktop's original after reinstall and uninstall", pristine, snapshot(t, tg.Root))
}

// install#1, step 1: a claude signed ad hoc is not Desktop's download and is never backed
// up as the original; tests whose originals are ad hoc can turn the check off.
func TestCheckRefusesAnAdHocOriginal(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	adHocSign(t, tg.Exe)
	before := snapshot(t, tg.Root)
	_, err := Install(tg, fakeSelf(t, home), nil)
	if err == nil || stepOf(t, err) != "check" || !strings.Contains(err.Error(), "signed ad hoc") {
		t.Fatalf("Install = %v, want a check refusal", err)
	}
	sameTree(t, "after the refusal", before, snapshot(t, tg.Root))
	if exists(backupDir(tg.Key)) {
		t.Error("an ad hoc bundle was backed up")
	}

	requireTeamSignature = false
	if action, err := Install(tg, fakeSelf(t, home), nil); err != nil || action != actionInstalled {
		t.Fatalf("Install with the check off = %q, %v", action, err)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after install and uninstall with the check off", before, snapshot(t, tg.Root))
}

func TestParseTeamIdentifier(t *testing.T) {
	cases := map[string]string{
		"Executable=/x\nAuthority=Developer ID Application: Example (ABCDE12345)\nTeamIdentifier=ABCDE12345\n":               "ABCDE12345",
		"Executable=/x\nCodeDirectory v=20400 flags=0x20002(adhoc,linker-signed)\nSignature=adhoc\nTeamIdentifier=not set\n": "",
		"Executable=/bin/ls\nPlatform identifier=26\nTeamIdentifier=not set\n":                                               "",
		"Signature=adhoc\nTeamIdentifier=ABCDE12345\n":                                                                       "",
		"": "",
	}
	for report, want := range cases {
		if got := parseTeamIdentifier(report); got != want {
			t.Errorf("parseTeamIdentifier(%q) = %q, want %q", report, got, want)
		}
	}
}

// install#2: adopting an earlier tool's install says that tool's configuration is not
// read, so a replaced prompt does not disappear without a word.
func TestAdoptWarnsThatEarlierConfigIsNotRead(t *testing.T) {
	home, _ := sandbox(t)
	d := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	s := fakeSSH(t, home, "2.1.345-0123456789ab")
	for _, tg := range []Target{d, s} {
		if err := os.Rename(tg.Exe, tg.realPath()); err != nil {
			t.Fatal(err)
		}
		write(t, tg.Exe, "#!/old/shim\n", 0o755)
		var out bytes.Buffer
		if action, err := Install(tg, fakeSelf(t, home), &out); err != nil || action != actionUpgraded {
			t.Fatalf("%s: adopt = %q, %v\n%s", tg.Kind, action, err, out.String())
		}
		if !strings.Contains(out.String(), "earlier tool") || !strings.Contains(out.String(), "own configuration") {
			t.Errorf("%s: no warning about the earlier tool's configuration:\n%s", tg.Kind, out.String())
		}
	}
}

// install#3: claude is still Desktop's original and claude.real a re-signed copy with no
// record (an earlier tool stopped before its swap). Nothing was adopted: claude.real is a
// leftover, and install starts fresh with a byte-for-byte backup.
func TestLeftoverRealBesideOriginalStartsFresh(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg.Root)
	write(t, tg.realPath(), readFile(t, tg.Exe), 0o755)
	adHocSign(t, tg.realPath())
	if _, ok, adopted := tg.Installed(); ok || adopted {
		t.Fatalf("Installed() = ok %v, adopted %v; want neither", ok, adopted)
	}
	var out bytes.Buffer
	action, err := Install(tg, fakeSelf(t, home), &out)
	if err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	if rec, _, _ := tg.Installed(); rec.Layout != LayoutResign || !hasBackup(tg.Key) {
		t.Errorf("layout %q, backup %v; want a fresh install with a backup", rec.Layout, hasBackup(tg.Key))
	}
	if !strings.Contains(out.String(), "removed the leftover claude.real") {
		t.Errorf("leftover not reported:\n%s", out.String())
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after install and uninstall", pristine, snapshot(t, tg.Root))
}

// install#4: with no backup and no claude.real, uninstall must not call a shim-sized
// claude "already moved back" and report success.
func TestUninstallRefusesWhenTheCLIIsGone(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if err := os.Rename(tg.Exe, tg.realPath()); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, "#!/old/shim\n", 0o755)
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(tg.realPath())
	var out bytes.Buffer
	err := Uninstall(tg, &out)
	if err == nil || stepOf(t, err) != "restore" || !strings.Contains(err.Error(), "the CLI file is gone") {
		t.Fatalf("Uninstall = %v, want a restore failure saying the CLI is gone\n%s", err, out.String())
	}
	if !exists(tg.recordPath()) {
		t.Error("the record went although nothing was restored")
	}
	var st bytes.Buffer
	Status(&st)
	if !strings.Contains(st.String(), "broken") {
		t.Errorf("status does not call the target broken:\n%s", st.String())
	}
}

// final#1: a shim-sized claude whose claude.real and record are both gone read as "not
// installed": uninstall said "nothing installed", status and doctor saw nothing wrong, and
// Desktop could not start that version (the shim exits 127 without its real CLI). It is
// broken whether or not a record is there: install refuses it at check, status and doctor
// flag it, and uninstall restores the bundle from the backup in state/originals/<key>.
func TestShimWithoutRealOrRecordIsBroken(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "2.1.345", "e2e7c90ab5e3")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	// Lose claude.real and the record; the shim stays.
	if err := errors.Join(os.Remove(tg.realPath()), os.Remove(tg.recordPath())); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(readFile(t, tg.Exe), "#!/fake/shim") {
		t.Fatal("claude is not the shim")
	}

	if f := tg.inspect(); f.state != stateBroken {
		t.Fatalf("state %d (cli %s, real %v, record %v), want broken", f.state, f.cli, f.real, f.hasRec)
	}
	if _, ok, adopted := tg.Installed(); ok || adopted {
		t.Fatalf("Installed() = ok %v, adopted %v", ok, adopted)
	}
	var out bytes.Buffer
	_, err := Install(tg, self, &out)
	if err == nil || stepOf(t, err) != "check" || !strings.Contains(err.Error(), "run souffleur uninstall") ||
		!strings.Contains(err.Error(), "too small to be the CLI") {
		t.Fatalf("Install = %v, want a check failure pointing at uninstall\n%s", err, out.String())
	}
	var st bytes.Buffer
	Status(&st)
	if !strings.Contains(st.String(), "broken: claude.real is missing beside a claude too small to be the CLI") {
		t.Errorf("status does not call the target broken:\n%s", st.String())
	}
	var doc bytes.Buffer
	if code := Doctor(&doc); code == 0 || !strings.Contains(doc.String(), "PROBLEM  claude.real is missing beside") {
		t.Errorf("doctor exit %d, want the broken target as a problem:\n%s", code, doc.String())
	}

	// Uninstall without a path takes it, and restores it from the backup.
	var stdout, stderr bytes.Buffer
	if code := Main(OpUninstall, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("uninstall exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "nothing installed") || !strings.Contains(stdout.String(), "restored") {
		t.Errorf("uninstall output:\n%s", stdout.String())
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))
	if exists(backupDir(tg.Key)) {
		t.Error("the backup is still there after the bundle was restored from it")
	}
	if l := lastLog(t); l.Op != "uninstall" || l.Action != actionUninstalled || l.Layout != LayoutResign {
		t.Errorf("installs.jsonl: %+v", l)
	}
	doc.Reset()
	if code := Doctor(&doc); code != 0 {
		t.Errorf("doctor after the restore exit %d:\n%s", code, doc.String())
	}
}

// final#1, without a backup: uninstall cannot bring the CLI back and says so, on macOS and
// on an SSH host.
func TestShimWithoutRealOrBackupNamesTheWayOut(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "2.1.345", "e2e7c90ab5e3")
	ssh := fakeSSH(t, home, "2.1.345-0123456789ab")
	self := fakeSelf(t, home)
	for _, x := range []Target{tg, ssh} {
		write(t, x.Exe, "#!/fake/shim\n", 0o755)
		if f := x.inspect(); f.state != stateBroken {
			t.Fatalf("%s: state %d, want broken", x.Key, f.state)
		}
		_, err := Install(x, self, nil)
		if err == nil || stepOf(t, err) != "check" || !strings.Contains(err.Error(), "run souffleur uninstall") {
			t.Errorf("%s: Install = %v, want a check failure pointing at uninstall", x.Key, err)
		}
		err = Uninstall(x, nil)
		if err == nil || stepOf(t, err) != "restore" || !strings.Contains(err.Error(), "the CLI file is gone") {
			t.Errorf("%s: Uninstall = %v, want a restore failure saying the CLI is gone", x.Key, err)
		}
	}
}

// final#5: the hook classified a Desktop-shaped CLI anywhere as desktop and installed into
// it, while PruneBackups keeps only the backups of version directories under Desktop's own
// claude-code directory, so the next Desktop session deleted that backup. Only Desktop's own
// directory is desktop now, spelled through a symlink or not.
func TestPruneOutsideDesktopRoot(t *testing.T) {
	home, _ := sandbox(t)
	live := fakeDesktop(t, home, "2.1.345", "e2e7c90ab5e3")
	beta := filepath.Join(home, "Library", "Application Support", "Claude-beta", "x", "claude-code")
	exe := fakeBundle(t, beta, "2.1.400", "abcdefabcdef")
	root := filepath.Join(beta, "2.1.400", "abcdefabcdef")
	pristine := snapshot(t, root)
	for _, p := range []string{exe, exe + realSuffix} {
		if got, ok := TargetForCLI(p); ok {
			t.Errorf("TargetForCLI(%s) = %+v, want no target outside %s", p, got, desktopRoot())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := Main(OpInstall, []string{root}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "is not a Desktop CLI") {
		t.Errorf("install %s: exit %d\n%s%s", root, code, stdout.String(), stderr.String())
	}
	sameTree(t, "the bundle outside Desktop's directory", pristine, snapshot(t, root))
	if exists(backupDir("2.1.400-abcdefabcdef")) {
		t.Error("a backup was taken of a bundle outside Desktop's directory")
	}

	if _, err := Install(live, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	if got := PruneBackups(); len(got) != 0 || !hasBackup(live.Key) {
		t.Fatalf("PruneBackups() = %v; the installed version's backup must stay", got)
	}

	// Desktop's own directory reached through a symlinked home is the same target, spelled
	// as Discover spells it.
	link := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(link, "Library", "Application Support", "Claude", "claude-code", "2.1.345", "e2e7c90ab5e3", "claude.app", "Contents", "MacOS", "claude.real")
	if got, ok := TargetForCLI(via); !ok || got != live {
		t.Errorf("TargetForCLI(%s) = %+v, %v; want %+v", via, got, ok, live)
	}
}

// install#4: after the earlier tool's own restore, "already moved back" is right because
// claude is original-sized again.
func TestUninstallAcceptsAlreadyMovedBack(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if err := os.Rename(tg.Exe, tg.realPath()); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, "#!/old/shim\n", 0o755)
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tg.realPath(), tg.Exe); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	if exists(tg.recordPath()) || !looksOriginal(tg.Exe) {
		t.Errorf("record left or claude not the CLI:\n%s", out.String())
	}
}

// install#5: Desktop deletes the version directory while an install is running. Neither
// the rollback nor a later restore may bring it back.
func TestRestoreNeverRecreatesTheVersionDirectory(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	versionDir := filepath.Dir(tg.Root)
	stepHook = func(s string) error {
		if s == "stage-shim" {
			os.RemoveAll(versionDir)
			return errors.New("the directory vanished")
		}
		return nil
	}
	var out bytes.Buffer
	if _, err := Install(tg, fakeSelf(t, home), &out); err == nil {
		t.Fatal("Install succeeded")
	}
	if exists(versionDir) {
		t.Fatalf("rollback recreated %s:\n%s", versionDir, out.String())
	}
	if !strings.Contains(out.String(), "version directory is gone") {
		t.Errorf("rollback did not say the directory is gone:\n%s", out.String())
	}
	// The backup it left is an orphan, which prune removes.
	if got := PruneBackups(); len(got) != 1 || got[0] != tg.Key {
		t.Errorf("PruneBackups() = %v, want the orphan %s", got, tg.Key)
	}

	// A version directory still there with its bundle gone: the bundle may be made again,
	// but only inside it.
	stepHook = nil
	home2, _ := sandbox(t)
	tg2 := fakeDesktop(t, home2, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg2.Root)
	if _, err := Install(tg2, fakeSelf(t, home2), nil); err != nil {
		t.Fatal(err)
	}
	m, err := loadManifestAt(backupDir(tg2.Key), tg2.Key)
	if err != nil {
		t.Fatal(err)
	}
	b := &backup{dir: backupDir(tg2.Key), m: m}
	os.RemoveAll(filepath.Dir(tg2.Root))
	if _, _, err := restoreTree(context.Background(), tg2.App, b); !errors.Is(err, errVersionGone) {
		t.Errorf("restoreTree into a removed version = %v, want errVersionGone", err)
	}
	if exists(filepath.Dir(tg2.Root)) {
		t.Error("restoreTree recreated the version directory")
	}
	os.MkdirAll(tg2.Root, 0o755)
	if _, _, err := restoreTree(context.Background(), tg2.App, b); err != nil {
		t.Fatalf("restoreTree into an empty version directory: %v", err)
	}
	if err := os.Remove(tg2.recordPath()); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	sameTree(t, "bundle restored inside its version directory", pristine, snapshot(t, tg2.Root))
}

// install#5, staging: the stage directory was made with MkdirAll, so a version directory
// Desktop deleted between two steps came back with it. A fresh install's rollback then found
// <root> there and restored a whole claude.app into it; an upgrade left an empty <root>, and
// PruneBackups never deleted that key's backup. Staging now makes the stage directory alone and
// fails when the version directory is gone.
func TestStagingNeverRecreatesTheVersionDirectory(t *testing.T) {
	for _, tt := range []struct{ op, failsAt string }{{"install", "stage-real"}, {"upgrade", "stage-shim"}} {
		t.Run(tt.op, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
			self := fakeSelf(t, home)
			if tt.op == "upgrade" {
				if _, err := Install(tg, self, nil); err != nil {
					t.Fatal(err)
				}
				build.Version = "2.0.0+test"
			}
			// Gone just before the first step that writes into it.
			stepHook = func(s string) error {
				if s == "entitlements" {
					if err := os.RemoveAll(tg.Root); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			}
			var out bytes.Buffer
			_, err := Install(tg, self, &out)
			stepHook = nil
			if err == nil || stepOf(t, err) != tt.failsAt || !errors.Is(err, errVersionGone) {
				t.Fatalf("Install = %v, want %s to fail because the version directory is gone\n%s", err, tt.failsAt, out.String())
			}
			if !strings.Contains(out.String(), "the backup is left for pruning") {
				t.Errorf("the rollback does not say the backup is left for pruning:\n%s", out.String())
			}
			if exists(tg.Root) {
				var left []string
				filepath.WalkDir(tg.Root, func(p string, _ fs.DirEntry, _ error) error {
					rel, _ := filepath.Rel(tg.Root, p)
					left = append(left, rel)
					return nil
				})
				t.Fatalf("%s exists again: %v\n%s", tg.Root, left, out.String())
			}
			if got := PruneBackups(); len(got) != 1 || got[0] != tg.Key {
				t.Errorf("PruneBackups() = %v, want the orphan %s", got, tg.Key)
			}
		})
	}
}

// install#6a: an install killed during the backup leaves <key>.partial; once Desktop
// removes that version, prune deletes it, and doctor says what happens to it.
func TestPruneRemovesOrphanPartialBackup(t *testing.T) {
	home, _ := sandbox(t)
	gone := fakeDesktop(t, home, "9.9.8", "aaaaaaaaaaaa")
	live := fakeDesktop(t, home, "9.9.9", "bbbbbbbbbbbb")
	for _, tg := range []Target{gone, live} {
		if err := cloneTree(context.Background(), tg.App, filepath.Join(backupDir(tg.Key)+".partial", "claude.app")); err != nil {
			t.Fatal(err)
		}
	}
	os.RemoveAll(filepath.Dir(gone.Root))
	var doc bytes.Buffer
	Doctor(&doc)
	if !strings.Contains(doc.String(), "version directory that is gone") {
		t.Errorf("doctor on an orphan partial:\n%s", doc.String())
	}
	if got := PruneBackups(); len(got) != 1 || got[0] != gone.Key+".partial" {
		t.Fatalf("PruneBackups() = %v, want [%s.partial]", got, gone.Key)
	}
	if exists(backupDir(gone.Key)+".partial") || !exists(backupDir(live.Key)+".partial") {
		t.Error("prune removed the wrong partial backup")
	}
}

// install#6b: prune decides by key, so a home directory moved to a new path does not make
// a live version's backup look orphaned.
func TestPruneKeepsBackupAfterHomeMoves(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	moved := home + "-moved"
	if err := os.Rename(home, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(moved, home) })
	t.Setenv("HOME", moved)
	t.Setenv("SOUFFLEUR_DIR", filepath.Join(moved, "souffleur"))
	if got := PruneBackups(); len(got) != 0 {
		t.Fatalf("PruneBackups() = %v after the home moved; the version is still installed", got)
	}
	// The record still names the old path; uninstall falls back to this config directory's.
	nt, _ := TargetForCLI(strings.Replace(tg.Exe, home, moved, 1))
	pristineAfterMove := snapshot(t, backupApp(nt.Key))
	if err := Uninstall(nt, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall from the moved home", withRoot(pristineAfterMove, "claude.app"), snapshot(t, nt.Root))
}

// install#6: any doubt about Desktop's directory keeps every backup.
func TestPruneKeepsBackupsWhenDesktopRootIsUnreadable(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	cc := filepath.Dir(filepath.Dir(tg.Root))
	if err := os.Rename(cc, cc+".away"); err != nil {
		t.Fatal(err)
	}
	if got := PruneBackups(); len(got) != 0 || !hasBackup(tg.Key) {
		t.Fatalf("PruneBackups() = %v with Desktop's directory missing", got)
	}
	os.Rename(cc+".away", cc)
	if err := os.Chmod(cc, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(cc, 0o755)
	if _, err := os.ReadDir(cc); err == nil {
		t.Skip("running with privileges that read a mode 0 directory")
	}
	if got := PruneBackups(); len(got) != 0 || !hasBackup(tg.Key) {
		t.Fatalf("PruneBackups() = %v with Desktop's directory unreadable", got)
	}
}

// install#7: two processes with different config directories share one lock per version
// directory, and the record names the backup so an uninstall from either finds it.
func TestLockAndBackupDoNotDependOnTheConfigDirectory(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg.Root)
	terminalDir := filepath.Join(home, "terminal-souffleur")
	t.Setenv("SOUFFLEUR_DIR", terminalDir)
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := tg.Installed()
	if want := filepath.Join(terminalDir, "state", "originals", tg.Key); rec.Backup != want {
		t.Errorf("record names backup %q, want %q", rec.Backup, want)
	}

	unlock, err := lockTarget(tg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOUFFLEUR_DIR", "") // the hook under Desktop: the default directory
	lockWait = 50 * time.Millisecond
	if _, err := lockTarget(tg); !errors.Is(err, ErrBusy) {
		t.Errorf("a second config directory took the same target's lock: %v", err)
	}
	unlock()

	var out bytes.Buffer
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	sameTree(t, "after an uninstall from the other config directory", pristine, snapshot(t, tg.Root))
	if exists(filepath.Join(terminalDir, "state", "originals", tg.Key)) {
		t.Error("the backup the record named was left behind")
	}
}

// install#8: a damaged backup and no claude.real: the error names the backup to delete and
// says the version needs reinstalling, and doctor names the same way out.
func TestDamagedBackupWithoutRealNamesTheWayOut(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(backupApp(tg.Key), "Contents", "Resources", "data.bin"))
	var doc bytes.Buffer
	Doctor(&doc)
	if !strings.Contains(doc.String(), "Delete "+backupDir(tg.Key)) {
		t.Errorf("doctor does not name the remedy:\n%s", doc.String())
	}
	os.Remove(tg.realPath())
	err := Uninstall(tg, nil)
	if err == nil || !strings.Contains(err.Error(), "Delete "+backupDir(tg.Key)) || !strings.Contains(err.Error(), "reinstall") {
		t.Fatalf("Uninstall = %v, want an error naming the backup to delete and a reinstall", err)
	}
}

// install#8: two uninstalls in a row with a damaged backup do not fail the same way
// forever: the first one already moves claude.real back.
func TestDamagedBackupDoesNotBlockUninstall(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(backupApp(tg.Key), "Contents", "Resources", "data.bin"))
	if err := Uninstall(tg, nil); err != nil {
		t.Fatalf("Uninstall with a damaged backup: %v", err)
	}
	if _, ok, adopted := tg.Installed(); ok || adopted || exists(tg.realPath()) {
		t.Error("still installed after the fallback")
	}
	// claude is now the re-signed copy, not Desktop's download: step 1 refuses to take it
	// for the original rather than back it up over the damaged backup.
	if _, err := Install(tg, fakeSelf(t, home), nil); err == nil || !strings.Contains(err.Error(), "signed ad hoc") {
		t.Fatalf("Install over a moved-back CLI = %v, want the ad hoc refusal", err)
	}
	// Where the check is off, the next install does not trust the damaged backup and takes a
	// fresh one.
	requireTeamSignature = false
	var out bytes.Buffer
	if _, err := Install(tg, fakeSelf(t, home), &out); err != nil || !strings.Contains(out.String(), "did not match its manifest") {
		t.Fatalf("Install = %v\n%s", err, out.String())
	}
	if m, err := loadManifestAt(backupDir(tg.Key), tg.Key); err != nil || (&backup{dir: backupDir(tg.Key), m: m}).verify() != nil {
		t.Errorf("the new backup does not verify: %v", err)
	}
}

// hook#5: /proc/<pid>/exe reports the resolved path, so a symlinked $HOME must not turn
// the SSH host's CLI into "other".
func TestSSHTargetThroughSymlinkedHome(t *testing.T) {
	sandbox(t)
	realHome := t.TempDir()
	link := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(realHome, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", link)
	if err := os.MkdirAll(filepath.Join(realHome, ".claude", "remote", "ccd-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	spelled := filepath.Join(link, ".claude", "remote", "ccd-cli", "2.1.345-abc")
	for _, exe := range []string{
		spelled, spelled + ".real",
		filepath.Join(realHome, ".claude", "remote", "ccd-cli", "2.1.345-abc"),
		filepath.Join(realHome, ".claude", "remote", "ccd-cli", "2.1.345-abc.real"),
	} {
		got, ok := TargetForCLI(exe)
		if !ok || got.Exe != spelled || got.Key != "2.1.345-abc" {
			t.Errorf("TargetForCLI(%s) = %+v, %v; want the target spelled under $HOME", exe, got, ok)
		}
	}
	if _, ok := TargetForCLI(filepath.Join(realHome, "elsewhere", "2.1.345-abc")); ok {
		t.Error("a file outside ccd-cli is a target")
	}
	if _, ok := TargetForCLI(spelled + ".souffleur.lock"); ok {
		t.Error("the lock file is a target")
	}
}

// contract#7: the manager's uninstall clears the hook's back-off state, so a person who
// uninstalls by hand does not count towards the hook giving up.
func TestUninstallClearsHealState(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	write(t, healPath(tg.Key), `{"v":1,"freshInstalls":2}`, 0o644)
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	if !exists(healPath(tg.Key)) {
		t.Fatal("install removed the heal state; only uninstall should")
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	if exists(healPath(tg.Key)) {
		t.Error("uninstall left state/heal/<key>.json")
	}
	// Also when there is nothing to uninstall.
	write(t, healPath(tg.Key), `{"v":1,"freshInstalls":2}`, 0o644)
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	if exists(healPath(tg.Key)) {
		t.Error("uninstall of a clean target left state/heal/<key>.json")
	}
}

// The record names its backup, and an upgrade keeps it.
func TestRecordNamesItsBackup(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(backupDir(tg.Key))
	if rec, _, _ := tg.Installed(); rec.Backup != want {
		t.Errorf("record backup %q, want %q", rec.Backup, want)
	}
	build.Version = "2.0.0+next"
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := tg.Installed(); rec.Backup != want || rec.Build != "2.0.0+next" {
		t.Errorf("record after upgrade %+v", rec)
	}
	// A record naming a directory that is not this key's backup is ignored.
	rec, _, _ := tg.Installed()
	rec.Backup = home
	if err := writeRecord(tg.recordPath(), rec); err != nil {
		t.Fatal(err)
	}
	if cands := backupCandidates(tg, rec); len(cands) != 1 || cands[0] != want {
		t.Errorf("backupCandidates = %v, want only %s", cands, want)
	}
}

// Deadline cuts the lock wait.
func TestDeadlineCutsTheLockWait(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	unlock, err := lockTarget(tg)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	lockWait = 10 * time.Second
	Deadline = time.Now().Add(100 * time.Millisecond)
	start := time.Now()
	if _, err := Install(tg, fakeSelf(t, home), nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("Install = %v, want ErrBusy", err)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("waited %s for the lock with 100 ms left before Deadline", waited)
	}
}

// Deadline cuts every tool, and the rollback still gets to restore the bundle.
func TestDeadlineCutsToolsAndRollbackFinishes(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg.Root)
	tools.hang = true // the staged shim never answers
	preflightTimeout = 10 * time.Second
	Deadline = time.Now().Add(300 * time.Millisecond)
	start := time.Now()
	var out bytes.Buffer
	_, err := Install(tg, fakeSelf(t, home), &out)
	if err == nil || stepOf(t, err) != "preflight" || !errors.Is(err, errOutOfTime) {
		t.Fatalf("Install = %v, want a preflight stopped by the deadline\n%s", err, out.String())
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s with 300 ms left before Deadline", took)
	}
	sameTree(t, "after a rollback past the deadline", pristine, snapshot(t, tg.Root))

	// With the deadline already past, no tool starts: the forward steps stop at once.
	tools.hang = false
	Deadline = time.Now().Add(-time.Second)
	if _, err := Install(tg, fakeSelf(t, home), nil); err == nil || !errors.Is(err, errOutOfTime) {
		t.Fatalf("Install past the deadline = %v", err)
	}
	sameTree(t, "after an install past the deadline", pristine, snapshot(t, tg.Root))
}

// Uninstall with a path or without one takes every target with anything of ours in it.
func TestUninstallAllTakesPutBackTargets(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg.Root)
	original := readFile(t, tg.Exe)
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	write(t, tg.Exe, original, 0o755)
	var stdout, stderr bytes.Buffer
	if code := Main(OpUninstall, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout.String(), stderr.String())
	}
	sameTree(t, "after uninstall of a put-back target", pristine, snapshot(t, tg.Root))
}

// A FIFO where the record belongs reads as an unreadable record at once: the hook calls
// Installed on every Desktop session and must never block on it.
func TestFIFOInPlaceOfTheRecordDoesNotBlock(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	pristine := snapshot(t, tg.Root)
	if err := syscall.Mkfifo(tg.recordPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		_, ok, adopted := tg.Installed()
		done <- ok || adopted
	}()
	select {
	case installed := <-done:
		if installed {
			t.Error("a FIFO record reads as installed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Installed blocked on a FIFO in place of the record")
	}
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after install over a FIFO record and uninstall", pristine, snapshot(t, tg.Root))
}

// The hook decides from the record it reads before it takes the lock, and Install upgraded
// whenever the record's build was not its own. Two sessions of different builds starting
// together let the one that got the lock second put its older shim back over the newer one,
// and a hook that saw no shim replaced one installed while it waited. InstallIfUnchanged reads
// the target again under the lock and leaves it alone when it no longer holds what the hook
// saw; Install, run by hand, has no such expectation and replaces any other build.
func TestInstallIfUnchangedLeavesAChangedTargetAlone(t *testing.T) {
	home, _ := sandbox(t)
	self := fakeSelf(t, home)
	for _, tg := range []Target{fakeDesktop(t, home, "9.9.9", "abcdef012345"), fakeSSH(t, home, "2.1.345-0123456789ab")} {
		t.Run(tg.Kind, func(t *testing.T) {
			build.Version = "0.1.0+aaaaaaa"
			if _, err := Install(tg, self, nil); err != nil {
				t.Fatal(err)
			}
			// Sessions of 0.2.0 and 0.3.0 both read 0.1.0, older than either, and go to upgrade.
			seen, _, _ := tg.Installed()
			build.Version = "0.3.0+ccccccc"
			if action, err := InstallIfUnchanged(tg, self, seen.Build, nil); err != nil || action != actionUpgraded {
				t.Fatalf("the session that got the lock first: %q, %v; want upgraded", action, err)
			}
			upgraded := snapshot(t, tg.Root)

			build.Version = "0.2.0+bbbbbbb"
			var out bytes.Buffer
			action, err := InstallIfUnchanged(tg, self, seen.Build, &out)
			if err != nil || action != actionNone {
				t.Fatalf("the session that waited: %q, %v; want none\n%s", action, err, out.String())
			}
			if !strings.Contains(out.String(), "build 0.3.0+ccccccc is installed now, where build 0.1.0+aaaaaaa was") {
				t.Errorf("output does not say why it left the target alone:\n%s", out.String())
			}
			sameTree(t, "after the session that waited", upgraded, snapshot(t, tg.Root))

			// A session that saw nothing installed leaves the shim installed meanwhile alone too.
			out.Reset()
			if action, err := InstallIfUnchanged(tg, self, "", &out); err != nil || action != actionNone ||
				!strings.Contains(out.String(), "where no shim of ours was") {
				t.Fatalf("a session that saw no shim: %q, %v; want none\n%s", action, err, out.String())
			}
			sameTree(t, "after the session that saw no shim", upgraded, snapshot(t, tg.Root))
			if l := lastLog(t); l.Build != "0.3.0+ccccccc" || l.Action != actionUpgraded {
				t.Errorf("installs.jsonl ends with %+v; the sessions that left the target alone log nothing", l)
			}

			// By hand, any other build is replaced, the same version from another commit included.
			build.Version = "0.3.0+ddddddd"
			if action, err := Install(tg, self, nil); err != nil || action != actionUpgraded {
				t.Fatalf("souffleur install of another commit: %q, %v; want upgraded", action, err)
			}
			if rec, _, _ := tg.Installed(); rec.Build != build.Version {
				t.Errorf("record build %q after the install by hand, want %q", rec.Build, build.Version)
			}

			// What the hook saw is still there: it installs as before.
			if err := Uninstall(tg, nil); err != nil {
				t.Fatal(err)
			}
			if action, err := InstallIfUnchanged(tg, self, "", nil); err != nil || action != actionInstalled {
				t.Fatalf("fresh install of a target still clean: %q, %v", action, err)
			}
			if err := Uninstall(tg, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Uninstall restored the bundle from the backup and left <root>/claude.staged, which is beside
// claude.app: an upgrade killed after its preflight left a re-signed shim and a link to
// claude.real there for good.
func TestUninstallFromBackupRemovesStagedFiles(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	build.Version = "2.0.0+test"
	stepHook = killAfter("preflight")
	mustPanic(t, func() { Install(tg, self, nil) })
	stepHook = nil
	if !exists(tg.stagedPath()) || !exists(tg.realStagedPath()) {
		t.Fatal("the kill did not leave the staged shim and claude.real")
	}
	var out bytes.Buffer
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "removed leftover claude.staged") || !strings.Contains(out.String(), "restored") {
		t.Errorf("uninstall output:\n%s", out.String())
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))
}

// doctor says souffleur install or uninstall removes a leftover of an interrupted run, but
// uninstall without a path skipped every clean version directory, so a leftover beside a clean
// CLI stayed however often it ran. It now takes those directories too.
func TestUninstallAllRemovesLeftoversBesideACleanCLI(t *testing.T) {
	home, _ := sandbox(t)
	d := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	s := fakeSSH(t, home, "2.1.345-0123456789ab")
	self := fakeSelf(t, home)
	pristineD, pristineS := snapshot(t, d.Root), snapshot(t, s.Root)
	stepHook = killAfter("stage-real")
	mustPanic(t, func() { Install(d, self, nil) })
	stepHook = nil
	write(t, s.realStagedPath(), "half a copy", 0o750) // an SSH install killed while copying F.real
	for _, x := range []struct {
		tg   Target
		left string
	}{{d, d.stageDir()}, {s, s.realStagedPath()}} {
		if f := x.tg.inspect(); f.state != stateClean || !exists(x.left) {
			t.Fatalf("%s: state %d, %s there: %v; want a clean target with a leftover", x.tg.Key, f.state, x.left, exists(x.left))
		}
	}
	var doc bytes.Buffer
	if code := Doctor(&doc); code == 0 || strings.Count(doc.String(), "(souffleur install or uninstall removes it)") != 2 {
		t.Fatalf("doctor exit %d, want both leftovers as problems:\n%s", code, doc.String())
	}

	var stdout, stderr bytes.Buffer
	if code := Main(OpUninstall, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("uninstall exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	if strings.Count(stdout.String(), "removed leftover") != 2 {
		t.Errorf("uninstall output:\n%s", stdout.String())
	}
	sameTree(t, "Desktop target after uninstall", pristineD, snapshot(t, d.Root))
	sameTree(t, "SSH target after uninstall", pristineS, snapshot(t, s.Root))
	doc.Reset()
	if code := Doctor(&doc); code != 0 {
		t.Errorf("doctor after uninstall exit %d:\n%s", code, doc.String())
	}

	// With nothing left, uninstall without a path still finds nothing.
	stdout.Reset()
	if code := Main(OpUninstall, nil, &stdout, &stderr); code != 0 || stdout.String() != "nothing installed\n" {
		t.Errorf("second uninstall exit %d:\n%s", code, stdout.String())
	}
}
