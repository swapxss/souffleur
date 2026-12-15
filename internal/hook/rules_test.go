package hook

// Regression tests for the review findings settled by docs/design.md v2. Each names the
// finding it covers; the scenario is the one the review reproduced.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/install"
	"github.com/swapxss/souffleur/internal/marker"
	"github.com/swapxss/souffleur/internal/proc"
)

// hook#0: an install that fails the same way at every session used to be re-run in full
// at every Desktop session start. Now three failures in a row at one step, with the CLI
// file unchanged, stop it until the file changes or the heal file goes.
func TestBackOff(t *testing.T) {
	preflight := &install.StepError{Step: "preflight", Err: errors.New("claude.staged --version did not finish within 10s")}

	t.Run("fresh install", func(t *testing.T) {
		w, key := desktopWorld(t)
		exe := w.cliFile("original CLI")
		w.installErr = preflight
		var actions []string
		for range 10 {
			actions = append(actions, w.runHook().Action)
		}
		want := []string{ActionFailed, ActionFailed, ActionFailed}
		for range 7 {
			want = append(want, ActionGaveUp)
		}
		if fmt.Sprint(actions) != fmt.Sprint(want) || len(w.calls) != backOffAfter {
			t.Fatalf("actions %q with %d install calls; want %q with %d", actions, len(w.calls), want, backOffAfter)
		}
		r := w.runHook()
		for _, s := range []string{"preflight", healPath(key)} {
			if !strings.Contains(r.Error, s) {
				t.Errorf("gave-up error %q does not contain %q", r.Error, s)
			}
		}
		if h := loadHeal(key); h.Step != "preflight" || h.Failures != backOffAfter || h.FailedAt == "" {
			t.Errorf("heal state %+v", h)
		}

		// Another CLI file at the same path deserves a fresh try, and success resets the count.
		os.WriteFile(exe, []byte("a different CLI file"), 0o755)
		w.installErr = nil
		if r := w.runHook(); r.Action != ActionInstalled {
			t.Fatalf("after the CLI changed: action %q (error %q)", r.Action, r.Error)
		}
		if h := loadHeal(key); h.Failures != 0 || h.Step != "" || len(h.FreshInstalls) != 1 {
			t.Fatalf("heal state after a success %+v", h)
		}
	})

	t.Run("a different step starts the count again", func(t *testing.T) {
		w, _ := desktopWorld(t)
		w.cliFile("original CLI")
		for _, step := range []string{"backup", "backup", "seal", "seal", "preflight", "preflight"} {
			w.installErr = &install.StepError{Step: step, Err: errors.New("no")}
			if r := w.runHook(); r.Action != ActionFailed || r.Step != step {
				t.Fatalf("action %q step %q, want failed at %s", r.Action, r.Step, step)
			}
		}
	})

	t.Run("a busy lock does not count", func(t *testing.T) {
		w, _ := desktopWorld(t)
		w.cliFile("original CLI")
		w.installErr = install.ErrBusy
		for range 5 {
			if r := w.runHook(); r.Action != ActionBusy {
				t.Fatalf("action %q, want busy", r.Action)
			}
		}
	})

	t.Run("deleting the heal file tries again", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.cliFile("original CLI")
		w.installErr = preflight
		for range backOffAfter + 1 {
			w.runHook()
		}
		os.Remove(healPath(key))
		if r := w.runHook(); r.Action != ActionFailed || len(w.calls) != backOffAfter+1 {
			t.Fatalf("action %q calls %d; want another try", r.Action, len(w.calls))
		}
	})

	t.Run("upgrade", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.cliFile("shim")
		w.recorded(key, oldBuild)
		w.desktopCLI()
		w.setMarker(400, oldBuild)
		w.installErr = preflight
		for range 6 {
			w.runHook()
		}
		if r := w.runHook(); r.Action != ActionGaveUp || len(w.calls) != backOffAfter {
			t.Fatalf("action %q after %d upgrade calls; want gave-up after %d", r.Action, len(w.calls), backOffAfter)
		}
	})

	t.Run("adopting an earlier tool's install", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.cliFile("earlier shim")
		w.state[key] = fakeInstall{adopted: true}
		w.installErr = preflight
		for range 6 {
			w.runHook()
		}
		if len(w.calls) != backOffAfter {
			t.Fatalf("%d install calls, want %d", len(w.calls), backOffAfter)
		}
	})
}

// hook#1 and contract#10: a newer shim, told by the marker's schema or by the record's
// version, used to be replaced by this older build because any build mismatch upgraded.
func TestNewerShimLeftAlone(t *testing.T) {
	const newer = "9.0.0+fffffff"
	t.Run("marker schema above ours", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.recorded(key, newer)
		w.desktopCLI()
		w.t.Setenv(marker.Env, marker.Marker{V: 1, Build: newer, Mode: "rewrite", Why: "ok", Pid: 400, Schema: config.Schema + 1, Dir: config.DirHash()}.String())
		r := w.runHook()
		if r.Action != ActionNone || !strings.Contains(r.Error, "schema") || len(w.calls) != 0 || r.Marker.State != marker.StateNewerSchema {
			t.Fatalf("action %q state %q error %q calls %q; want none, newer-schema, a schema error, no calls", r.Action, r.Marker.State, r.Error, w.calls)
		}
	})
	t.Run("record of a newer version, consent given", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.recorded(key, newer)
		w.desktopCLI()
		w.setMarker(400, newer)
		r := w.runHook()
		if r.Action != ActionNone || !strings.Contains(r.Error, newer) || len(w.calls) != 0 {
			t.Fatalf("action %q error %q calls %q; want none with the newer build named, no calls", r.Action, r.Error, w.calls)
		}
	})
	// final nit 8: two builds of one version from different commits compare equal, so with
	// consent the hook upgraded between them, and two plugin copies replaced each other's shim
	// at every session. Only a strictly newer version is installed automatically.
	t.Run("same version, another commit", func(t *testing.T) {
		w, key := desktopWorld(t)
		other := strings.SplitN(testBuild, "+", 2)[0] + "+0000000"
		w.recorded(key, other)
		w.desktopCLI()
		w.setMarker(400, other)
		r := w.runHook()
		if r.Action != ActionNone || len(w.calls) != 0 || !strings.Contains(r.Error, other) ||
			!strings.Contains(r.Error, "`souffleur install` replaces it by hand") {
			t.Fatalf("action %q error %q calls %q; want none, an error saying souffleur install replaces it, no calls", r.Action, r.Error, w.calls)
		}
	})
	t.Run("an older version is still upgraded", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.recorded(key, oldBuild)
		w.desktopCLI()
		w.setMarker(400, oldBuild)
		if r := w.runHook(); r.Action != ActionUpgraded || r.Error != "" {
			t.Fatalf("action %q error %q; want upgraded", r.Action, r.Error)
		}
	})
}

func TestCompareBuilds(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"0.1.0+3c91ecc", "0.2.0+abc1234", -1},
		{"0.2.0+abc1234", "0.1.0+3c91ecc", 1},
		{"0.2.0+abc1234", "0.2.0+0000000", 0},
		{"0.10.0+a", "0.9.0+b", 1},
		{"1.0.0", "0.99.99", 1},
		{"v1.2.3+x", "1.2.3", 0},
		{"1.0.0-rc.1+a", "1.0.0+a", -1},
		{"1.0.0-rc.2", "1.0.0-rc.10", -1},
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"1.0.0-1", "1.0.0-alpha", -1},
		{"1.0.0-beta", "1.0.0-alpha", 1},
		{"dev", "0.0.1", -1},
		{"0.0.1", "dev", 1},
		{"dev", "dev", 0},
		{"1.2", "1.2.0", -1},
		{"1.2.3-", "1.2.3", -1},
		{"", "0.1.0", -1},
	}
	for _, tt := range tests {
		if got := compareBuilds(tt.a, tt.b); got != tt.want {
			t.Errorf("compareBuilds(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

// hook#2: `off` returned before the uninstall rule, so a restore requested with
// /souffleur desktop off never happened while off existed, and no report said why.
func TestOffStillRestores(t *testing.T) {
	w, key := desktopWorld(t)
	w.recorded(key, testBuild)
	w.desktopCLI()
	w.setMarker(400, testBuild)
	w.touch("off")
	w.touch("uninstall")
	r := w.runHook()
	if r.Action != ActionUninstalled || fmt.Sprint(w.calls) != "[uninstall "+key+"]" || w.exists("uninstall") {
		t.Fatalf("action %q calls %q uninstall request kept %v; want uninstalled, the request gone", r.Action, w.calls, w.exists("uninstall"))
	}
	// The next session, still off, has nothing left to restore and says it is off.
	if r := w.runHook(); r.Action != ActionOff || len(w.calls) != 1 {
		t.Fatalf("next session: action %q calls %q", r.Action, w.calls)
	}
}

// hook#3: Desktop put its original claude back but left claude.real and the record. The
// review found every session reported as spare, forever. With install's definition of
// "installed" (claude not original-sized) the hook heals it. Uses the real
// install.Target.Installed on a real layout under the test's home.
func TestPutBackBundleIsHealed(t *testing.T) {
	w, key := desktopWorld(t)
	installedIn = install.Target.Installed
	m := w.macOS("2.1.345", "e2e7c90ab5e3")
	if err := os.MkdirAll(m, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(m, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(60_000_000); err != nil { // original-sized, and sparse
		t.Fatal(err)
	}
	f.Close()
	os.WriteFile(filepath.Join(m, "claude.real"), []byte("left behind"), 0o755)
	root := filepath.Dir(filepath.Dir(filepath.Dir(m)))
	os.WriteFile(filepath.Join(root, ".souffleur.json"), []byte(`{"v":1,"build":"`+testBuild+`","layout":"resign"}`), 0o644)

	r := w.runHook()
	if r.Action == ActionSpare || fmt.Sprint(w.calls) != "[install "+key+"]" {
		t.Fatalf("action %q calls %q; want the put-back directory reinstalled, not reported as spare", r.Action, w.calls)
	}
}

// hook#6: the hook had no overall deadline and wrote its report only at the very end, so
// a hook killed at Claude Code's timeout left nothing behind.
func TestDeadlineAndProvisionalReport(t *testing.T) {
	check := func(t *testing.T, w *world, step string) {
		t.Helper()
		if left := time.Until(install.Deadline); left < budget-5*time.Second || left > budget {
			t.Errorf("install.Deadline is %v away during %s, want about %v", left, step, budget)
		}
		// What a hook killed right now leaves behind.
		r, ok := w.report(session)
		if !ok || r.Action != ActionInstalling || r.Step != step || r.Surface != install.KindDesktop {
			t.Errorf("report during %s: %+v (written %v); want action installing, step %s", step, r, ok, step)
		}
	}
	t.Run("install", func(t *testing.T) {
		w, _ := desktopWorld(t)
		inner := installTo
		installTo = func(tg install.Target, self, seen string, out install.Writer) (string, error) {
			check(t, w, "install")
			return inner(tg, self, seen, out)
		}
		if r := w.runHook(); r.Action != ActionInstalled {
			t.Fatalf("final action %q", r.Action)
		}
	})
	t.Run("upgrade", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.recorded(key, oldBuild)
		w.desktopCLI()
		w.setMarker(400, oldBuild)
		inner := installTo
		installTo = func(tg install.Target, self, seen string, out install.Writer) (string, error) {
			check(t, w, "upgrade")
			return inner(tg, self, seen, out)
		}
		if r := w.runHook(); r.Action != ActionUpgraded {
			t.Fatalf("final action %q", r.Action)
		}
	})
	t.Run("uninstall", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.recorded(key, testBuild)
		w.touch("uninstall")
		inner := uninstallFrom
		uninstallFrom = func(tg install.Target, out install.Writer) error {
			check(t, w, "uninstall")
			return inner(tg, out)
		}
		if r := w.runHook(); r.Action != ActionUninstalled {
			t.Fatalf("final action %q", r.Action)
		}
	})
	t.Run("the deadline is set on every run", func(t *testing.T) {
		w := newWorld(t)
		w.procs(400, proc.Proc{Pid: 400, PPid: 1, Exe: "/usr/local/bin/claude"})
		w.runHook()
		if !install.Deadline.After(time.Now()) {
			t.Errorf("install.Deadline %v is not set ahead", install.Deadline)
		}
	})
}

// contract#2: SOUFFLEUR_DIR set in Claude Code's settings reaches the hook but not the
// shim, so the two read different directories. The marker's dir hash shows it.
func TestConfigDirMismatch(t *testing.T) {
	tests := []struct {
		name      string
		dir       func() string
		wantSame  string // "true", "false", or "absent"
		wantError bool
	}{
		{"same directory", config.DirHash, "true", false},
		{"another directory", func() string { return "0123456789ab" }, "false", true},
		// final#3: nothing can be told from a marker without dir, so sameDir stays out of the
		// report; the hook used to write false, which readers took for "another directory".
		{"marker from a shim without the key", func() string { return "" }, "absent", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, key := desktopWorld(t)
			w.recorded(key, testBuild)
			w.desktopCLI()
			raw := marker.Marker{V: 1, Build: testBuild, Mode: "rewrite", Why: "ok", Pid: 400, Schema: 1, Dir: tt.dir()}.String()
			if tt.dir() == "" {
				raw = strings.TrimSuffix(raw, ";dir=") // as a shim from before the key writes it
			}
			w.t.Setenv(marker.Env, raw)
			r := w.runHook()
			same := "absent"
			if r.Marker.SameDir != nil {
				same = fmt.Sprint(*r.Marker.SameDir)
			}
			if r.Action != ActionNone || same != tt.wantSame || (r.Error != "") != tt.wantError {
				t.Fatalf("action %q sameDir %s error %q; want none, sameDir %s, error %v", r.Action, same, r.Error, tt.wantSame, tt.wantError)
			}
			b, err := os.ReadFile(filepath.Join(w.dir, "state", "sessions", session+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if has := strings.Contains(string(b), `"sameDir"`); has != (tt.wantSame != "absent") {
				t.Errorf("the written report has sameDir: %v, want %v\n%s", has, tt.wantSame != "absent", b)
			}
			if tt.wantError && !strings.Contains(r.Error, config.Dir()) {
				t.Errorf("error %q does not name the hook's directory", r.Error)
			}
		})
	}

	t.Run("after the decision's own error", func(t *testing.T) {
		w, _ := desktopWorld(t)
		w.desktopCLI()
		w.t.Setenv(marker.Env, marker.Marker{V: 1, Build: oldBuild, Pid: 400, Schema: 1, Dir: "0123456789ab"}.String())
		w.installErr = &install.StepError{Step: "seal", Err: errors.New("codesign failed")}
		r := w.runHook()
		if r.Action != ActionFailed || r.Step != "seal" || !strings.HasPrefix(r.Error, "codesign failed") || !strings.Contains(r.Error, "another config directory") {
			t.Fatalf("action %q step %q error %q", r.Action, r.Step, r.Error)
		}
	})
}

// contract#4: a marker whose pid matched but whose protocol was unknown was reported as
// present and not valid, which readers render as "inherited". The report now carries
// marker.State's classification and the pid.
func TestMarkerStates(t *testing.T) {
	tests := []struct {
		name, raw        string
		state            string
		wantPid          int
		wantValid        bool
		wantErr          bool
		wantPresent      bool
		wantInstallCalls int
	}{
		{"no marker", "", marker.StateNone, 0, false, false, false, 1},
		{"inherited", "v=1;build=" + oldBuild + ";pid=390;schema=1", marker.StateInherited, 390, false, false, true, 1},
		{"not a marker", "not a marker", marker.StateInherited, 0, false, false, true, 1},
		{"unknown protocol", "v=2;build=9.0.0+fffffff;pid=400;schema=1", marker.StateUnknownProtocol, 400, false, true, true, 0},
		{"newer schema", "v=1;build=9.0.0+fffffff;pid=400;schema=2", marker.StateNewerSchema, 400, false, true, true, 0},
		{"ours", "v=1;build=" + testBuild + ";pid=400;schema=1", marker.StateOurs, 400, true, false, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _ := desktopWorld(t)
			w.desktopCLI()
			w.t.Setenv(marker.Env, tt.raw)
			r := w.runHook()
			mr := r.Marker
			if mr.State != tt.state || mr.Pid != tt.wantPid || mr.Valid != tt.wantValid || mr.Present != tt.wantPresent || (r.Error != "") != tt.wantErr {
				t.Errorf("marker %+v error %q; want state %s pid %d valid %v present %v error %v", mr, r.Error, tt.state, tt.wantPid, tt.wantValid, tt.wantPresent, tt.wantErr)
			}
			if len(w.calls) != tt.wantInstallCalls {
				t.Errorf("calls %q, want %d", w.calls, tt.wantInstallCalls)
			}
		})
	}
}

// contract#7: the give-up rule counted every fresh install ever made, so two undo events
// weeks apart ended in gave-up. Only three needs within 7 days count now.
func TestGiveUpOnlyWithinTheWindow(t *testing.T) {
	w, key := desktopWorld(t)
	w.cliFile("original CLI")
	w.clock = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	working := func() {
		w.desktopCLI()
		w.setMarker(400, testBuild)
		if r := w.runHook(); r.Action != ActionNone {
			t.Fatalf("working session: %q", r.Action)
		}
		os.Unsetenv(marker.Env)
		w.procs(400, proc.Proc{Pid: 400, PPid: 1, Exe: w.macOS("2.1.345", "e2e7c90ab5e3") + "/claude"})
	}
	var log []string
	for range 4 {
		log = append(log, w.runHook().Action)
		working()
		working()
		delete(w.state, key)                       // undone once
		w.clock = w.clock.Add(10 * 24 * time.Hour) // weeks of sessions in between
	}
	if fmt.Sprint(log) != fmt.Sprint([]string{ActionInstalled, ActionInstalled, ActionInstalled, ActionInstalled}) {
		t.Fatalf("first session after each undo, 10 days apart: %q; want installed every time", log)
	}
}

// contract#8: an installed shim of an older build, without consent, was reported as
// no-consent, which status rendered as "not installed". No-consent now means nothing is
// installed.
func TestNoConsentOnlyWhenNothingInstalled(t *testing.T) {
	w, key := desktopWorld(t)
	os.Remove(filepath.Join(w.dir, "consent"))
	w.recorded(key, oldBuild)
	w.desktopCLI()
	w.setMarker(400, oldBuild)
	r := w.runHook()
	want := "installed build " + oldBuild + ", not upgraded: Desktop is not opted in"
	if r.Action != ActionNone || r.Error != want || len(w.calls) != 0 {
		t.Fatalf("action %q error %q calls %q; want none, %q, no calls", r.Action, r.Error, w.calls, want)
	}

	delete(w.state, key)
	os.Unsetenv(marker.Env)
	if r := w.runHook(); r.Action != ActionNoConsent || r.Error != "" {
		t.Fatalf("nothing installed: action %q error %q; want no-consent", r.Action, r.Error)
	}
}

// Step 11: pruning keeps the newest 200 reports and compose records and never the current
// session's, however old; backups are pruned on Desktop sessions only.
func TestHousekeeping(t *testing.T) {
	w, _ := desktopWorld(t)
	base := time.Now().Add(-time.Hour)
	compose := filepath.Join(w.dir, "state", "compose")
	os.MkdirAll(compose, 0o755)
	for i := range keepReports + 5 {
		p := filepath.Join(compose, fmt.Sprintf("other-%03d.json", i))
		os.WriteFile(p, []byte("{}"), 0o644)
		mt := base.Add(time.Duration(i) * time.Second)
		os.Chtimes(p, mt, mt)
	}
	mine := filepath.Join(compose, session+".json")
	os.WriteFile(mine, []byte("{}"), 0o644)
	oldest := base.Add(-24 * time.Hour) // a long session: older than every other record
	os.Chtimes(mine, oldest, oldest)

	w.runHook()
	entries, _ := os.ReadDir(compose)
	if len(entries) != keepReports {
		t.Errorf("%d compose records kept, want %d", len(entries), keepReports)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("the current session's compose record was pruned: %v", err)
	}
	if w.prunes != 1 {
		t.Errorf("PruneBackups called %d times on a Desktop session, want 1", w.prunes)
	}

	t.Run("not on other sessions", func(t *testing.T) {
		w := newWorld(t)
		w.procs(400, proc.Proc{Pid: 400, PPid: 1, Exe: "/usr/local/bin/claude"})
		w.runHook()
		if w.prunes != 0 {
			t.Errorf("PruneBackups called %d times on a terminal session", w.prunes)
		}
	})
	t.Run("also when off", func(t *testing.T) {
		w, _ := desktopWorld(t)
		w.touch("off")
		w.runHook()
		if w.prunes != 1 {
			t.Errorf("PruneBackups called %d times while off", w.prunes)
		}
	})
}

// A heal file that is a FIFO must not hang the session: it is read through config.ReadFile.
func TestHealFileFIFO(t *testing.T) {
	w, key := desktopWorld(t)
	os.MkdirAll(filepath.Join(w.dir, "state", "heal"), 0o755)
	if err := syscall.Mkfifo(healPath(key), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	done := make(chan struct{})
	go func() {
		run(strings.NewReader(hookInput(session)))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the hook blocked on a FIFO in state/heal")
	}
	if r, _ := w.report(session); r.Action != ActionInstalled {
		t.Errorf("action %q (error %q)", r.Action, r.Error)
	}
}

// cliFile writes the Desktop CLI file the back-off rule measures and returns its path.
func (w *world) cliFile(content string) string {
	w.t.Helper()
	m := w.macOS("2.1.345", "e2e7c90ab5e3")
	if err := os.MkdirAll(m, 0o755); err != nil {
		w.t.Fatal(err)
	}
	p := filepath.Join(m, "claude")
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		w.t.Fatal(err)
	}
	return p
}

// contract#3, seen from the hook: it runs in the session's working directory, so a
// relative SOUFFLEUR_DIR used to put its report inside the person's project. config.Dir
// now ignores a relative value and expands a leading ~/.
func TestRelativeConfigDirStaysOutOfTheProject(t *testing.T) {
	tests := []struct{ value, wantDir string }{
		{"souf", filepath.Join(".claude", "souffleur")},
		{"~/souf", "souf"},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			w := newWorld(t)
			w.procs(400, proc.Proc{Pid: 400, PPid: 1, Exe: "/usr/local/bin/claude"})
			project := t.TempDir()
			t.Chdir(project)
			t.Setenv("SOUFFLEUR_DIR", tt.value)
			run(strings.NewReader(hookInput(session)))
			if _, err := os.Stat(filepath.Join(w.home, tt.wantDir, "state", "sessions", session+".json")); err != nil {
				t.Errorf("report not under the home directory: %v", err)
			}
			if entries, _ := os.ReadDir(project); len(entries) != 0 {
				t.Errorf("the hook wrote into the project: %v", entries)
			}
		})
	}
}

// Back-off compared only the CLI file, so three failures by one build stopped every build that
// came after it: a plugin update with a fixed shim, the usual remedy for a shim that fails its
// own preflight, never got a try. The heal state now records the build that failed, and another
// build counts afresh.
func TestBackOffEndsWithANewBuild(t *testing.T) {
	preflight := &install.StepError{Step: "preflight", Err: errors.New("the staged shim crashed")}
	const fixed = "0.3.0+fixed00"
	backedOffTwice := []string{ActionFailed, ActionFailed, ActionFailed, ActionGaveUp,
		ActionFailed, ActionFailed, ActionFailed, ActionGaveUp}
	for _, tt := range []struct {
		name  string
		setup func(w *world, key string)
		want  string
	}{
		{"fresh install", func(w *world, key string) { w.cliFile("original CLI") }, ActionInstalled},
		{"upgrade", func(w *world, key string) {
			w.cliFile("old shim")
			w.recorded(key, oldBuild)
			w.desktopCLI()
			w.setMarker(400, oldBuild)
		}, ActionUpgraded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, key := desktopWorld(t)
			tt.setup(w, key)
			w.installErr = preflight
			var actions []string
			for range backOffAfter + 1 {
				actions = append(actions, w.runHook().Action)
			}
			// A plugin update brings another build, which gets tries of its own and backs off
			// on its own failures.
			build.Version = fixed
			for range backOffAfter + 1 {
				actions = append(actions, w.runHook().Action)
			}
			if fmt.Sprint(actions) != fmt.Sprint(backedOffTwice) || len(w.calls) != 2*backOffAfter {
				t.Fatalf("actions %q with %d install calls; want %q with %d", actions, len(w.calls), backedOffTwice, 2*backOffAfter)
			}
			w.installErr = nil
			build.Version = "0.3.1+fixed01"
			if r := w.runHook(); r.Action != tt.want {
				t.Fatalf("the next build: action %q (error %q), want %s", r.Action, r.Error, tt.want)
			}
		})
	}

	// A heal file from before the build was recorded was written by an older build than any
	// that reads it, so it does not stop this one.
	t.Run("heal file without a build", func(t *testing.T) {
		w, key := desktopWorld(t)
		exe := w.cliFile("original CLI")
		old := fmt.Sprintf(`{"v":1,"key":%q,"step":"preflight","failures":%d,"size":%d,"failedAt":"2026-12-13T10:00:00Z","at":"2026-12-13T10:00:00Z"}`,
			key, backOffAfter, fileSize(exe))
		os.MkdirAll(filepath.Join(w.dir, "state", "heal"), 0o755)
		if err := os.WriteFile(healPath(key), []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		if r := w.runHook(); r.Action != ActionInstalled || len(w.calls) != 1 {
			t.Fatalf("action %q (error %q) with %d install calls; want installed", r.Action, r.Error, len(w.calls))
		}
	})
}

// The hook reads the version directory before it takes the lock, so it tells install what it
// saw there, and install, holding the lock, leaves a directory another session changed in the
// meantime alone. The session that waited then reports none and leaves the heal state, which
// it read before the other session's run wrote its own, as that run left it.
func TestInstallIsToldWhatTheHookSaw(t *testing.T) {
	const newer = "0.3.0+ccccccc"
	tests := []struct {
		name     string
		setup    func(w *world, key string)
		meantime func(w *world, key string) // what another session does while this one waits for the lock
		want     string
		wantSeen string
	}{
		{
			name:  "fresh install",
			setup: func(w *world, key string) {},
			want:  ActionInstalled,
		},
		{
			name:  "adopting an earlier tool's install",
			setup: func(w *world, key string) { w.state[key] = fakeInstall{adopted: true} },
			want:  ActionUpgraded,
		},
		{
			name: "upgrade",
			setup: func(w *world, key string) {
				w.recorded(key, oldBuild)
				w.desktopCLI()
				w.setMarker(400, oldBuild)
			},
			want: ActionUpgraded, wantSeen: oldBuild,
		},
		{
			name: "upgrade, while a newer build is installed by another session",
			setup: func(w *world, key string) {
				w.recorded(key, oldBuild)
				w.desktopCLI()
				w.setMarker(400, oldBuild)
			},
			meantime: func(w *world, key string) { w.recorded(key, newer) },
			want:     ActionNone, wantSeen: oldBuild,
		},
		{
			name:     "fresh install, while another session installs",
			setup:    func(w *world, key string) {},
			meantime: func(w *world, key string) { w.recorded(key, newer) },
			want:     ActionNone,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, key := desktopWorld(t)
			w.cliFile("CLI")
			tt.setup(w, key)
			heal := fmt.Sprintf(`{"v":1,"key":%q,"step":"seal","failures":1,"size":1,"build":%q,"at":"2026-12-13T10:00:00Z"}`, key, testBuild)
			os.MkdirAll(filepath.Join(w.dir, "state", "heal"), 0o755)
			os.WriteFile(healPath(key), []byte(heal), 0o644)
			if tt.meantime != nil {
				inner := installTo
				installTo = func(tg install.Target, self, seen string, out install.Writer) (string, error) {
					tt.meantime(w, key)
					return inner(tg, self, seen, out)
				}
			}
			r := w.runHook()
			if r.Action != tt.want || r.Error != "" || fmt.Sprint(w.seen) != fmt.Sprint([]string{tt.wantSeen}) {
				t.Fatalf("action %q error %q seen %q; want %s, no error, seen [%s]", r.Action, r.Error, w.seen, tt.want, tt.wantSeen)
			}
			if tt.meantime != nil {
				if got := w.state[key].rec.Build; got != newer {
					t.Errorf("record build %q, want the other session's %s", got, newer)
				}
				if b, _ := os.ReadFile(healPath(key)); string(b) != heal {
					t.Errorf("the heal state changed:\n%s", b)
				}
			}
		})
	}
}
