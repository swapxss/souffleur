package install

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
)

func TestSSHInstallThenUninstallRestoresFile(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeSSH(t, home, "2.1.345-0123456789ab")
	self := fakeSelf(t, home)
	before := snapshot(t, tg.Root)
	original := readFile(t, tg.Exe)

	// The staged shim must reach the real CLI the way it will once in place.
	tools.onShim = func(path string) error {
		link, realCLI := path+realSuffix, tg.realPath()
		a, errA := os.Stat(link)
		b, errB := os.Stat(realCLI)
		if errA != nil || errB != nil || !os.SameFile(a, b) {
			return errors.New("the staged shim cannot see the real CLI")
		}
		return nil
	}

	var out bytes.Buffer
	action, err := Install(tg, self, &out)
	if err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	if readFile(t, tg.Exe) != readFile(t, self) {
		t.Error("the CLI's place does not hold this binary")
	}
	if fi, _ := os.Stat(tg.Exe); fi.Mode().Perm() != 0o755 {
		t.Errorf("shim mode %o, want 755", fi.Mode().Perm())
	}
	if readFile(t, tg.realPath()) != original {
		t.Error("F.real is not byte-identical to the original")
	}
	if fi, _ := os.Stat(tg.realPath()); fi.Mode().Perm() != 0o750 {
		t.Errorf("F.real mode %o, want the original's 750", fi.Mode().Perm())
	}
	if exists(tg.stagedPath() + realSuffix) {
		t.Error("the preflight link was left behind")
	}
	if strings.Contains(tools.callLog(), "codesign") {
		t.Error("the Linux layout must not sign anything")
	}
	rec, ok, _ := tg.Installed()
	if !ok || rec.Layout != LayoutRename || rec.Build != build.Version || rec.Original.SHA256 == "" {
		t.Errorf("record %+v", rec)
	}
	if !strings.HasSuffix(tg.recordPath(), "2.1.345-0123456789ab.souffleur.json") {
		t.Errorf("record path %s", tg.recordPath())
	}

	out.Reset()
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "sha256 matches the original") {
		t.Errorf("uninstall did not verify:\n%s", out.String())
	}
	sameTree(t, "after uninstall", before, snapshot(t, tg.Root))
}

func TestSSHEveryStepFailingRollsBack(t *testing.T) {
	for _, s := range []string{"check", "stage-real", "stage-shim", "preflight", "swap", "record"} {
		t.Run(s, func(t *testing.T) {
			home, _ := sandbox(t)
			tg := fakeSSH(t, home, "2.1.345-0123456789ab")
			before := snapshot(t, tg.Root)
			stepHook = failHookAt(s)
			_, err := Install(tg, fakeSelf(t, home), nil)
			if err == nil || stepOf(t, err) != s {
				t.Fatalf("Install = %v, want a failure at %s", err, s)
			}
			sameTree(t, "after rollback", before, snapshot(t, tg.Root))
			if l := lastLog(t); l.Action != actionFailed || l.Step != s {
				t.Errorf("log line %+v", l)
			}
		})
	}
}

func TestSSHUpgradeAndAdopt(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeSSH(t, home, "2.1.345-0123456789ab")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	first, _, _ := tg.Installed()

	build.Version = "2.0.0+next"
	write(t, self, "#!/fake/shim v2\n", 0o755)
	action, err := Install(tg, self, nil)
	if err != nil || action != actionUpgraded {
		t.Fatalf("upgrade = %q, %v", action, err)
	}
	if rec, _, _ := tg.Installed(); rec.Build != "2.0.0+next" || rec.Original.SHA256 != first.Original.SHA256 {
		t.Errorf("record %+v", rec)
	}
	if readFile(t, tg.Exe) != "#!/fake/shim v2\n" {
		t.Error("shim not replaced")
	}

	// Drop the record: what the earlier shell installer left looks like this.
	os.Remove(tg.recordPath())
	if _, ok, adopted := tg.Installed(); ok || !adopted {
		t.Fatal("not seen as adopted")
	}
	action, err = Install(tg, self, nil)
	if err != nil || action != actionUpgraded {
		t.Fatalf("adopt = %q, %v", action, err)
	}
	if rec, _, _ := tg.Installed(); rec.Layout != LayoutRename || rec.Original.SHA256 != first.Original.SHA256 {
		t.Errorf("adopted record %+v, want the original's hash taken from F.real", rec)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))
}

func TestSSHUpgradeFailureAfterSwapRestoresOriginal(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeSSH(t, home, "2.1.345-0123456789ab")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	if _, err := Install(tg, self, nil); err != nil {
		t.Fatal(err)
	}
	installed := snapshot(t, tg.Root)
	build.Version = "2.0.0+next"

	stepHook = failHookAt("preflight")
	if _, err := Install(tg, self, nil); err == nil {
		t.Fatal("upgrade succeeded")
	}
	sameTree(t, "after a failure before the swap", installed, snapshot(t, tg.Root))

	stepHook = failHookAt("record")
	if _, err := Install(tg, self, nil); err == nil {
		t.Fatal("upgrade succeeded")
	}
	sameTree(t, "after a failure after the swap", pristine, snapshot(t, tg.Root))
}

func TestSSHUninstallRefusesWhenOriginalIsGone(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeSSH(t, home, "2.1.345-0123456789ab")
	if _, err := Install(tg, fakeSelf(t, home), nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(tg.realPath())
	err := Uninstall(tg, nil)
	if err == nil || stepOf(t, err) != "restore" || !strings.Contains(err.Error(), "the CLI file is gone") {
		t.Fatalf("Uninstall = %v, want a restore failure saying the CLI is gone", err)
	}
	if !exists(tg.recordPath()) {
		t.Error("the record went although the original was not restored")
	}
}
