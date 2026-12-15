package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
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

// final#2: status worded the marker from present and valid alone, so a newer shim read as
// "inherited", and printed "failed at" whenever a report had a step or an error, so a
// gave-up, a busy lock or a provisional report read as a failure. The marker state is read
// and worded as /souffleur status words it, and the error as each action means it.
func TestStatusWordsEveryMarkerStateAndAction(t *testing.T) {
	parse := func(js string) sessionReport {
		t.Helper()
		var rep sessionReport
		if err := json.Unmarshal([]byte(js), &rep); err != nil {
			t.Fatalf("%v: %s", err, js)
		}
		return rep
	}
	markers := []struct {
		name, marker, want, not string
	}{
		{"none", `{"present":false,"state":"none","valid":false,"pid":0}`, "none (the session did not start through a shim)", ""},
		{"inherited", `{"present":true,"state":"inherited","valid":false,"pid":390,"build":"0.1.0+3c91ecc"}`,
			"inherited from another process, not this session's shim", ""},
		{"unknown protocol", `{"present":true,"state":"unknown-protocol","valid":false,"v":2,"schema":1,"pid":400,"build":"9.0.0+fffffff"}`,
			"a shim with marker protocol v=2 runs this session; left alone, update the plugin or replace the shim with souffleur install", "newer"},
		{"unknown protocol, no number", `{"present":true,"state":"unknown-protocol","valid":false}`,
			"a shim with a marker protocol this build does not know runs this session", "newer"},
		{"newer schema", `{"present":true,"state":"newer-schema","valid":false,"v":1,"schema":2,"pid":400}`,
			"a newer shim that understands a newer config schema (2) runs this session; left alone, update the plugin", "inherited"},
		{"ours", `{"present":true,"state":"ours","valid":true,"v":1,"schema":1,"pid":400,"build":"0.1.0+3c91ecc","mode":"rewrite","why":"ok","sameDir":true}`,
			"rewrite/ok, build 0.1.0+3c91ecc", "another config directory"},
		{"ours, another directory", `{"present":true,"state":"ours","valid":true,"build":"0.1.0+3c91ecc","mode":"rewrite","why":"ok","sameDir":false}`,
			"rewrite/ok, build 0.1.0+3c91ecc; it reads another config directory than the hook", ""},
		{"ours, a shim without dir", `{"present":true,"state":"ours","valid":true,"build":"0.1.0+3c91ecc","mode":"passthrough","why":"off"}`,
			"passthrough/off, build 0.1.0+3c91ecc", "another config directory"},
		{"ours, switched off", `{"present":true,"state":"ours","valid":true,"build":"0.1.0+3c91ecc","mode":"passthrough","why":"off"}`,
			"passthrough/off, build 0.1.0+3c91ecc", "does not recognise"},
		{"ours, no stream-json found", `{"present":true,"state":"ours","valid":true,"build":"0.1.0+3c91ecc","mode":"passthrough","why":"not-stream"}`,
			"passthrough/not-stream, build 0.1.0+3c91ecc; Desktop started this CLI in a way the shim does not recognise", ""},
		{"ours, arguments unreadable", `{"present":true,"state":"ours","valid":true,"build":"0.1.0+3c91ecc","mode":"passthrough","why":"args-env-unparsed"}`,
			"passthrough/args-env-unparsed, build 0.1.0+3c91ecc; Desktop started this CLI in a way the shim does not recognise", ""},
		{"ours, older than the plugin", `{"present":true,"state":"ours","valid":true,"build":"0.0.9+aaaaaaa","mode":"rewrite","why":"ok"}`,
			"rewrite/ok, build 0.0.9+aaaaaaa; the plugin is at 0.1.0+3c91ecc", ""},
		{"before states, no marker", `{"present":false,"valid":false}`, "none (the session did not start through a shim)", ""},
		{"before states, valid", `{"present":true,"valid":true,"build":"0.1.0+3c91ecc","mode":"rewrite","why":"ok"}`, "rewrite/ok, build 0.1.0+3c91ecc", ""},
		{"before states, not valid", `{"present":true,"valid":false}`, "inherited from another process", ""},
		{"a state this build does not know", `{"present":true,"state":"from-the-future"}`, "state from-the-future", ""},
	}
	for _, m := range markers {
		got := describeMarker(parse(`{"build":"0.1.0+3c91ecc","action":"none","marker":` + m.marker + `}`))
		if !strings.Contains(got, m.want) || (m.not != "" && strings.Contains(got, m.not)) {
			t.Errorf("marker %s: %q, want %q without %q", m.name, got, m.want, m.not)
		}
	}

	// Each action through status's own printer, from a report as the hook writes it.
	sandbox(t)
	dir := config.Path("state", "sessions")
	actions := []struct {
		action, step, err string
		want              []string
	}{
		{"none", "", "", nil},
		{"none", "", "the shim speaks marker protocol v=2", []string{"note: the shim speaks marker protocol v=2"}},
		{"off", "", "", nil},
		{"no-consent", "", "", nil},
		{"spare", "", "", nil},
		{"installing", "install", "", []string{"the hook was stopped mid-install; the next Desktop session tries again"}},
		{"installing", "upgrade", "the shim reads another config directory", []string{
			"the hook was stopped mid-upgrade; the next Desktop session tries again", "note: the shim reads another config directory"}},
		{"installing", "uninstall", "", []string{"the hook was stopped mid-uninstall; the next Desktop session tries again"}},
		{"installed", "", "", nil},
		{"upgraded", "", "", nil},
		{"uninstalled", "remove-uninstall-file", "EACCES", []string{"note: remove-uninstall-file: EACCES"}},
		{"busy", "install", "another install holds the lock", []string{"note: install: another install holds the lock"}},
		{"gave-up", "give-up-rule", "delete /cfg/state/heal/k.json to try again", []string{"note: give-up-rule: delete /cfg/state/heal/k.json to try again"}},
		{"failed", "seal", "codesign: boom\n--- output ---\nseal failed", []string{"failed at seal: codesign: boom\n        --- output ---\n        seal failed"}},
		{"failed", "", "", []string{"failed at -: -"}},
	}
	for _, a := range actions {
		os.RemoveAll(dir)
		rep, _ := json.Marshal(map[string]any{
			"v": 1, "at": "2026-12-14T05:00:00Z", "build": "1.0.0+test", "source": "startup", "surface": "desktop",
			"cli": "/x/claude", "key": "2.1.345-e2e7c90ab5e3", "action": a.action, "step": a.step, "error": a.err, "ms": 12,
			"marker": map[string]any{"present": false, "state": "none", "valid": false, "v": 0, "schema": 0, "pid": 0, "build": "", "mode": "", "why": ""},
		})
		write(t, filepath.Join(dir, "s.json"), string(rep), 0o644)
		var out bytes.Buffer
		printSessions(&out, 1)
		// What follows the report's header and marker lines.
		lines := strings.SplitN(out.String(), "\n", 3)
		got := strings.TrimSuffix(lines[len(lines)-1], "\n")
		want := ""
		for i, w := range a.want {
			if i > 0 {
				want += "\n"
			}
			want += "      " + w
		}
		if len(lines) != 3 || got != want {
			t.Errorf("action %s step %q error %q:\n%s\nwant under the marker line:\n%s", a.action, a.step, a.err, out.String(), want)
		}
		if a.action != "failed" && strings.Contains(out.String(), "failed at") {
			t.Errorf("action %s reads as a failure:\n%s", a.action, out.String())
		}
	}

	// Through status, as the hook writes a report: the error's further lines stay indented.
	os.RemoveAll(dir)
	write(t, config.Path("state", "sessions", "s-1.json"), `{"v":1,"at":"2026-12-14T05:00:00Z","build":"1.0.0+test","source":"startup",
		"surface":"desktop","key":"2.1.345-e2e7c90ab5e3","marker":{"present":true,"state":"newer-schema","valid":false,"v":1,"schema":2,"pid":400},
		"action":"failed","step":"seal","error":"codesign: boom\nsecond line","ms":12}`, 0o644)
	var out bytes.Buffer
	Status(&out)
	for _, want := range []string{
		"marker: a newer shim that understands a newer config schema (2) runs this session",
		"      failed at seal: codesign: boom\n        second line\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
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
			return func() { os.RemoveAll(tg.stageDir()) }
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
			unlock, err := lockTarget(ssh)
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
	unlock, err := lockTarget(tg)
	if err != nil {
		t.Fatal(err)
	}
	write(t, tg.stagedPath(), "x", 0o755)
	code, out := doc()
	unlock()
	os.RemoveAll(tg.stageDir())
	if code != 0 || !strings.Contains(out, "an install is running") {
		t.Errorf("busy target: exit %d:\n%s", code, out)
	}
}
