package install

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTargetForCLI(t *testing.T) {
	home, _ := sandbox(t)
	cc := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code")
	macos := filepath.Join(cc, "2.1.345", "e2e7c90ab5e3", "claude.app", "Contents", "MacOS")
	ssh := filepath.Join(home, ".claude", "remote", "ccd-cli")
	desktop := Target{
		Kind: KindDesktop, Key: "2.1.345-e2e7c90ab5e3",
		Root: filepath.Join(cc, "2.1.345", "e2e7c90ab5e3"),
		App:  filepath.Join(cc, "2.1.345", "e2e7c90ab5e3", "claude.app"),
		Exe:  filepath.Join(macos, "claude"),
	}
	remote := Target{Kind: KindSSH, Key: "2.1.345-d76275ff5422", Root: ssh, Exe: filepath.Join(ssh, "2.1.345-d76275ff5422")}

	cases := []struct {
		exe  string
		want Target
		ok   bool
	}{
		{filepath.Join(macos, "claude"), desktop, true},
		{filepath.Join(macos, "claude.real"), desktop, true},
		{filepath.Join(macos, "..", "MacOS", "claude"), desktop, true},
		// Desktop's shape elsewhere than Desktop's claude-code directory is not a target:
		// PruneBackups would take its backup at the next Desktop session.
		{"/elsewhere/claude-code/1.0.0/abc/claude.app/Contents/MacOS/claude", Target{}, false},
		{filepath.Join(home, "Library", "Application Support", "Claude-beta", "claude-code", "2.1.345", "e2e7c90ab5e3",
			"claude.app", "Contents", "MacOS", "claude"), Target{}, false},
		{filepath.Join(macos, "claude.staged"), Target{}, false},
		{filepath.Join(macos, "node"), Target{}, false},
		{"/elsewhere/other/1.0.0/abc/claude.app/Contents/MacOS/claude", Target{}, false},
		{"/elsewhere/claude-code/1.0.0/abc/Claude.app/Contents/MacOS/claude", Target{}, false},
		{"/elsewhere/claude-code/.hidden/abc/claude.app/Contents/MacOS/claude", Target{}, false},
		{"relative/claude-code/1.0.0/abc/claude.app/Contents/MacOS/claude", Target{}, false},
		{filepath.Join(ssh, "2.1.345-d76275ff5422"), remote, true},
		{filepath.Join(ssh, "2.1.345-d76275ff5422.real"), remote, true},
		{filepath.Join(ssh, "2.1.345-d76275ff5422.staged"), Target{}, false},
		{filepath.Join(ssh, "2.1.345-d76275ff5422.real.staged"), Target{}, false},
		{filepath.Join(ssh, "2.1.345-d76275ff5422.staged.real"), Target{}, false},
		{filepath.Join(ssh, "2.1.345-d76275ff5422.souffleur.json"), Target{}, false},
		{filepath.Join(ssh, ".lock"), Target{}, false},
		{filepath.Join(home, ".claude", "remote", "2.1.345-d76275ff5422"), Target{}, false},
		{"/usr/local/bin/claude", Target{}, false},
	}
	for _, c := range cases {
		got, ok := TargetForCLI(c.exe)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("TargetForCLI(%s) = %+v, %v; want %+v, %v", c.exe, got, ok, c.want, c.ok)
		}
	}
}

// fixedCopy makes the copy of tg's claude.app that Desktop runs sessions from, and returns its claude.
func fixedCopy(t *testing.T, tg Target, slot string) string {
	t.Helper()
	dst := filepath.Join(filepath.Dir(desktopRoot()), "claude-code-fixed", slot, "claude.app")
	for _, rel := range []string{"Info.plist", "MacOS/claude"} {
		write(t, filepath.Join(dst, "Contents", rel), readFile(t, filepath.Join(tg.App, "Contents", rel)), 0o755)
	}
	return filepath.Join(dst, "Contents", "MacOS", "claude")
}

// A new version runs from Desktop's fixed-path copy until the shim is in its version directory,
// so the copy has to lead there.
func TestTargetForFixedCopy(t *testing.T) {
	home, _ := sandbox(t)
	old := fakeDesktop(t, home, "2.1.345", "aaaaaaaaaaaa")
	tg := fakeDesktop(t, home, "2.1.346", "bbbbbbbbbbbb")
	expect := func(what, exe string, want Target, wantOK bool) {
		t.Helper()
		if got, ok := TargetForCLI(exe); ok != wantOK || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: TargetForCLI(%s) = %+v, %v; want %+v, %v", what, exe, got, ok, want, wantOK)
		}
	}
	a, b := fixedCopy(t, old, "a"), fixedCopy(t, tg, "b")
	expect("slot a", a, old, true)
	expect("slot b", b, tg, true)
	if got, err := resolveTarget(filepath.Dir(b)); err != nil || got.Key != tg.Key {
		t.Errorf("souffleur install <copy>: %+v, %v", got, err)
	}

	// The shim goes into the version directory, the copy keeps running and still leads there.
	self := fakeSelf(t, home)
	if action, err := Install(tg, self, os.Stderr); err != nil || action != "installed" {
		t.Fatalf("install: %s, %v", action, err)
	}
	expect("after the install", b, tg, true)

	// Two builds of one version: the program decides, or its backup once the shim is there.
	other := fakeDesktop(t, home, "2.1.346", "cccccccccccc")
	expect("two builds, the copy's has the shim", b, tg, true)
	expect("two builds, the copy's does not", fixedCopy(t, other, "a"), other, true)

	// Nothing on disk matches: Desktop's CLI all the same, with nothing to install into.
	nowhere := Target{Kind: KindDesktop}
	os.RemoveAll(tg.Root)
	os.RemoveAll(other.Root)
	expect("the version directory is gone", b, nowhere, true)
	if _, err := resolveTarget(b); err == nil {
		t.Error("souffleur install took a copy of a version that is gone")
	}
	os.Remove(filepath.Join(filepath.Dir(filepath.Dir(b)), "Info.plist"))
	expect("a copy without Info.plist", b, nowhere, true)

	// The same shape elsewhere, or deeper in the folder, is not Desktop's copy.
	support := filepath.Join(home, "Library", "Application Support")
	tail := filepath.Join("claude.app", "Contents", "MacOS", "claude")
	for _, exe := range []string{
		filepath.Join("/elsewhere/claude-code-fixed/a", tail),
		filepath.Join(support, "Claude-beta", "claude-code-fixed", "a", tail),
		filepath.Join(support, "Claude", "claude-code-fixed", "a", "aside", tail),
		filepath.Join(support, "Claude", "claude-code-fixed", tail),
		filepath.Join(support, "Claude", "claude-code-fixed", "a", "claude"),
	} {
		expect("elsewhere", exe, Target{}, false)
	}
}

func TestDiscover(t *testing.T) {
	home, _ := sandbox(t)
	a := fakeDesktop(t, home, "2.1.340", "aaaaaaaaaaaa")
	b := fakeDesktop(t, home, "2.1.345", "bbbbbbbbbbbb")
	cc := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code")
	// A version directory still downloading, and a stray file: neither is a target.
	os.MkdirAll(filepath.Join(cc, "2.1.346", "cccccccccccc", "claude.app", "Contents", "MacOS"), 0o755)
	write(t, filepath.Join(cc, "README"), "x", 0o644)

	s1 := fakeSSH(t, home, "2.1.345-111111111111")
	ssh := s1.Root
	write(t, filepath.Join(ssh, "2.1.345-111111111111.real"), "x", 0o755)
	write(t, filepath.Join(ssh, "2.1.345-111111111111.staged"), "x", 0o755)
	write(t, filepath.Join(ssh, "2.1.345-111111111111.souffleur.json"), "{}", 0o644)
	write(t, filepath.Join(ssh, ".partial"), "x", 0o644)
	os.Mkdir(filepath.Join(ssh, "subdir"), 0o755)
	// Only F.real left (an interrupted uninstall) still names F.
	write(t, filepath.Join(ssh, "2.1.344-222222222222.real"), "x", 0o755)
	s2, _ := TargetForCLI(filepath.Join(ssh, "2.1.344-222222222222"))

	got := Discover()
	want := []Target{a, b, s2, s1}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Discover() =\n%+v\nwant\n%+v", got, want)
	}

	scanDesktop, scanSSH = true, false
	if got := Discover(); !reflect.DeepEqual(got, []Target{a, b}) {
		t.Errorf("desktop only: %+v", got)
	}
	scanDesktop, scanSSH = false, true
	if got := Discover(); !reflect.DeepEqual(got, []Target{s2, s1}) {
		t.Errorf("ssh only: %+v", got)
	}

	// Both roots can be pointed elsewhere.
	other := t.TempDir()
	savedD, savedS := desktopRoot, sshRoot
	t.Cleanup(func() { desktopRoot, sshRoot = savedD, savedS })
	desktopRoot = func() string { return filepath.Join(other, "claude-code") }
	sshRoot = func() string { return filepath.Join(other, "ccd") }
	scanDesktop, scanSSH = true, true
	if got := Discover(); len(got) != 0 {
		t.Errorf("empty roots: %+v", got)
	}
	write(t, filepath.Join(other, "ccd", "9.9.9-x"), "x", 0o755)
	if got := Discover(); len(got) != 1 || got[0].Key != "9.9.9-x" {
		t.Errorf("injected ssh root: %+v", got)
	}
}
