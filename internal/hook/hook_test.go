package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/install"
	"github.com/swapxss/souffleur/internal/marker"
	"github.com/swapxss/souffleur/internal/proc"
)

const (
	testBuild = "0.2.0+abc1234"
	oldBuild  = "0.1.0+3c91ecc"
	hookPid   = 500
	hookExe   = "/opt/plugin/dist/souffleur"
	session   = "0f1e2d3c-4b5a-6978-8a9b-0c1d2e3f4a5b"
)

// world is a fake machine: a process table, the install state of each version directory,
// and the config directory. It replaces the hook's seams for one test.
type world struct {
	t     *testing.T
	dir   string // SOUFFLEUR_DIR
	home  string
	table proc.Map

	state  map[string]fakeInstall    // install state by key
	known  map[string]install.Target // every target Discover lists
	calls  []string                  // "install <key>", "uninstall <key>"
	seen   []string                  // the build each install call was told the hook found installed
	reads  int                       // how often the process table was asked for
	prunes int                       // how often install.PruneBackups was called
	clock  time.Time                 // what the hook's now() returns; zero means the real clock

	installOut    string
	installErr    error
	installAction string
	uninstallErr  error
}

type fakeInstall struct {
	rec         install.Record
	ok, adopted bool
}

func newWorld(t *testing.T) *world {
	w := &world{
		t:     t,
		dir:   t.TempDir(),
		home:  t.TempDir(),
		table: proc.Map{},
		state: map[string]fakeInstall{},
		known: map[string]install.Target{},
	}
	t.Setenv("SOUFFLEUR_DIR", w.dir)
	t.Setenv("HOME", w.home)
	t.Setenv(marker.Env, "")
	os.Unsetenv(marker.Env) // the machine running the tests may itself sit behind a shim

	// Put every seam back when the test ends, whatever the test changed.
	p, s, e, tf, ii, it, uf, d, v := processTable, selfPid, selfExe, targetFor, installedIn, installTo, uninstallFrom, discover, build.Version
	pb, nw, dl := pruneBackups, now, install.Deadline
	t.Cleanup(func() {
		processTable, selfPid, selfExe, targetFor, installedIn, installTo, uninstallFrom, discover, build.Version = p, s, e, tf, ii, it, uf, d, v
		pruneBackups, now, install.Deadline = pb, nw, dl
	})

	processTable = func() proc.Table { w.reads++; return w.table }
	selfPid = func() int { return hookPid }
	selfExe = func() (string, error) { return hookExe, nil }
	targetFor = w.classify
	installedIn = w.installed
	installTo = w.install
	uninstallFrom = w.uninstall
	discover = w.discover
	pruneBackups = func() []string { w.prunes++; return nil }
	now = func() time.Time {
		if w.clock.IsZero() {
			return time.Now()
		}
		return w.clock
	}
	build.Version = testBuild
	return w
}

// macOS returns the MacOS directory of a Desktop version directory under the fake home.
func (w *world) macOS(version, hash string) string {
	return filepath.Join(w.home, "Library", "Application Support", "Claude", "claude-code", version, hash, "claude.app", "Contents", "MacOS")
}

func (w *world) ccdCLI(name string) string {
	return filepath.Join(w.home, ".claude", "remote", "ccd-cli", name)
}

var desktopShape = regexp.MustCompile(`/claude-code/([^/]+)/([^/]+)/claude\.app/Contents/MacOS/claude(\.real)?$`)

// classify mirrors design.md "The hook" step 6, so these tests do not depend on the
// install package's implementation. TestRealClassifier checks the two agree.
func (w *world) classify(exe string) (install.Target, bool) {
	cc := filepath.Join(w.home, "Library", "Application Support", "Claude", "claude-code") + "/"
	if m := desktopShape.FindStringSubmatch(exe); m != nil && strings.HasPrefix(exe, cc) {
		app := exe[:strings.LastIndex(exe, "/Contents/MacOS/")]
		root := filepath.Dir(app)
		t := install.Target{Kind: install.KindDesktop, Key: m[1] + "-" + m[2], Root: root, App: app,
			Exe: filepath.Join(app, "Contents", "MacOS", "claude")}
		w.known[t.Key] = t
		return t, true
	}
	if dir := w.ccdCLI(""); filepath.Dir(exe) == filepath.Clean(dir) {
		name := strings.TrimSuffix(filepath.Base(exe), ".real")
		t := install.Target{Kind: install.KindSSH, Key: name, Root: filepath.Dir(exe), Exe: filepath.Join(filepath.Dir(exe), name)}
		w.known[t.Key] = t
		return t, true
	}
	return install.Target{}, false
}

func (w *world) installed(t install.Target) (install.Record, bool, bool) {
	s := w.state[t.Key]
	return s.rec, s.ok, s.adopted
}

// install is install.InstallIfUnchanged: seen is the build the hook found installed, and a
// target that holds something else by now is left alone.
func (w *world) install(t install.Target, self, seen string, out install.Writer) (string, error) {
	w.calls = append(w.calls, "install "+t.Key)
	w.seen = append(w.seen, seen)
	if self != hookExe {
		w.t.Errorf("Install got self %q, want %q", self, hookExe)
	}
	io.WriteString(out, w.installOut)
	if w.installErr != nil {
		return "", w.installErr
	}
	if w.installAction != "" {
		return w.installAction, nil
	}
	if s := w.state[t.Key]; s.rec.Build != seen {
		return ActionNone, nil
	}
	action := ActionInstalled
	if s := w.state[t.Key]; s.ok || s.adopted {
		action = ActionUpgraded
	}
	w.state[t.Key] = fakeInstall{rec: install.Record{V: 1, Build: build.Version, Layout: install.LayoutResign}, ok: true}
	return action, nil
}

func (w *world) uninstall(t install.Target, out install.Writer) error {
	w.calls = append(w.calls, "uninstall "+t.Key)
	if w.uninstallErr != nil {
		return w.uninstallErr
	}
	delete(w.state, t.Key)
	return nil
}

func (w *world) discover() []install.Target {
	var ts []install.Target
	for _, t := range w.known {
		ts = append(ts, t)
	}
	return ts
}

// recorded marks key as holding our shim of the given build.
func (w *world) recorded(key, b string) {
	w.state[key] = fakeInstall{rec: install.Record{V: 1, Build: b, Layout: install.LayoutResign}, ok: true}
}

// procs puts the hook, launch.sh and Claude Code's sh -c above cli, then the given chain.
func (w *world) procs(cli int, chain ...proc.Proc) {
	w.table[hookPid] = proc.Proc{Pid: hookPid, PPid: 499, Exe: hookExe}
	w.table[499] = proc.Proc{Pid: 499, PPid: 498, Exe: "/bin/sh"}
	w.table[498] = proc.Proc{Pid: 498, PPid: cli, Exe: "/bin/sh"}
	for _, p := range chain {
		w.table[p.Pid] = p
	}
}

func (w *world) touch(name string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, name), nil, 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) exists(rel ...string) bool {
	_, err := os.Stat(filepath.Join(append([]string{w.dir}, rel...)...))
	return err == nil
}

// setMarker sets SOUFFLEUR_SHIM as a shim that exec'd the CLI with process id pid would
// have, reading the same config directory as the hook.
func (w *world) setMarker(pid int, b string) {
	w.t.Setenv(marker.Env, marker.Marker{V: 1, Build: b, Mode: "rewrite", Why: "ok", Pid: pid, Schema: 1, Dir: config.DirHash()}.String())
}

// desktopCLI is the process table of a Desktop session whose CLI (pid 400) runs as
// claude.real: the shim exec'd it with argv[0] set to the real CLI's path.
func (w *world) desktopCLI() {
	w.procs(400,
		proc.Proc{Pid: 400, PPid: 380, Exe: w.macOS("2.1.345", "e2e7c90ab5e3") + "/claude.real"},
		proc.Proc{Pid: 380, PPid: 1, Exe: "/Applications/Claude.app/Contents/MacOS/Claude"})
}

func hookInput(id string) string {
	return fmt.Sprintf(`{"session_id":%q,"transcript_path":"/tmp/t.jsonl","cwd":"/tmp","hook_event_name":"SessionStart","source":"startup"}`, id)
}

// runHook runs the hook in-process for session and returns its report.
func (w *world) runHook() Report {
	w.t.Helper()
	run(strings.NewReader(hookInput(session)))
	r, ok := w.report(session)
	if !ok {
		w.t.Fatalf("no report written for %s", session)
	}
	return r
}

func (w *world) report(id string) (Report, bool) {
	b, err := os.ReadFile(filepath.Join(w.dir, "state", "sessions", id+".json"))
	if err != nil {
		return Report{}, false
	}
	var r Report
	if err := json.Unmarshal(b, &r); err != nil {
		w.t.Fatalf("report %s: %v\n%s", id, err, b)
	}
	return r, true
}

func TestChains(t *testing.T) {
	type tc struct {
		name        string
		setup       func(w *world)
		wantSurface string
		wantKey     string
		wantAction  string
		wantPresent bool
		wantValid   bool
		wantCalls   []string
	}
	const key = "2.1.345-e2e7c90ab5e3"
	desktopHelper := "/Applications/Claude.app/Contents/Frameworks/Claude Helper.app/Contents/MacOS/Claude Helper"
	tests := []tc{
		{
			name: "terminal claude",
			setup: func(w *world) {
				w.touch("consent")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 300, Exe: "/usr/local/bin/claude"},
					proc.Proc{Pid: 300, PPid: 1, Exe: "-zsh"})
			},
			wantSurface: "other", wantAction: ActionNone,
		},
		{
			name: "VS Code",
			setup: func(w *world) {
				w.touch("consent")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: "/opt/test/.vscode/extensions/anthropic.claude-code-2.1.345-darwin-arm64/resources/native-binary/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: "/Applications/Visual Studio Code.app/Contents/Frameworks/Code Helper (Plugin).app/Contents/MacOS/Code Helper (Plugin)"})
			},
			wantSurface: "other", wantAction: ActionNone,
		},
		{
			// The shim always execs; a marker naming the CLI's parent was set for another
			// process and inherited.
			name: "marker pid is the CLI's parent",
			setup: func(w *world) {
				w.touch("consent")
				w.recorded(key, testBuild)
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 390, Exe: m + "/claude.real"},
					proc.Proc{Pid: 390, PPid: 380, Exe: m + "/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
				w.setMarker(390, testBuild)
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionSpare, wantPresent: true, wantValid: false,
		},
		{
			name: "Desktop CLI the shim exec'd (marker pid is the CLI)",
			setup: func(w *world) {
				w.touch("consent")
				w.recorded(key, testBuild)
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: m + "/claude.real"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
				w.setMarker(400, testBuild)
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionNone, wantPresent: true, wantValid: true,
		},
		{
			name: "terminal claude started from a Desktop session's Bash tool",
			setup: func(w *world) {
				w.touch("consent")
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(450,
					proc.Proc{Pid: 450, PPid: 440, Exe: "/usr/local/bin/claude"},
					proc.Proc{Pid: 440, PPid: 400, Exe: "/bin/zsh"},
					proc.Proc{Pid: 400, PPid: 390, Exe: m + "/claude.real"},
					proc.Proc{Pid: 390, PPid: 380, Exe: m + "/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
				w.setMarker(390, testBuild) // inherited from the outer session
			},
			wantSurface: "other", wantAction: ActionNone, wantPresent: true, wantValid: false,
		},
		{
			name: "nested claude -p from the Desktop bundle inherits the outer marker",
			setup: func(w *world) {
				w.touch("consent")
				w.recorded(key, testBuild)
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(450,
					proc.Proc{Pid: 450, PPid: 440, Exe: m + "/claude.real"},
					proc.Proc{Pid: 440, PPid: 400, Exe: "/bin/zsh"},
					proc.Proc{Pid: 400, PPid: 390, Exe: m + "/claude.real"},
					proc.Proc{Pid: 390, PPid: 380, Exe: m + "/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
				w.setMarker(390, testBuild)
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionSpare, wantPresent: true, wantValid: false,
		},
		{
			name: "SSH host CLI the shim exec'd",
			setup: func(w *world) {
				w.touch("consent")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: w.ccdCLI("2.1.345.real")},
					proc.Proc{Pid: 380, PPid: 1, Exe: "/usr/sbin/sshd"})
				w.setMarker(400, testBuild)
			},
			wantSurface: "ssh", wantKey: "2.1.345", wantAction: ActionNone, wantPresent: true, wantValid: true,
		},
		{
			name: "SSH host CLI without a shim only reports, even with consent",
			setup: func(w *world) {
				w.touch("consent")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: w.ccdCLI("2.1.345")},
					proc.Proc{Pid: 380, PPid: 1, Exe: "/usr/sbin/sshd"})
			},
			wantSurface: "ssh", wantKey: "2.1.345", wantAction: ActionNone,
		},
		{
			name: "prewarmed spare: installed after it started, so no marker",
			setup: func(w *world) {
				w.touch("consent")
				w.recorded(key, testBuild)
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: m + "/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionSpare,
		},
		{
			name: "Desktop CLI behind an older shim is upgraded",
			setup: func(w *world) {
				w.touch("consent")
				w.recorded(key, oldBuild)
				w.desktopCLI()
				w.setMarker(400, oldBuild)
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionUpgraded, wantPresent: true, wantValid: true,
			wantCalls: []string{"install " + key},
		},
		{
			name: "Desktop CLI without a shim and without consent",
			setup: func(w *world) {
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: m + "/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionNoConsent,
		},
		{
			name: "Desktop CLI without a shim, with consent",
			setup: func(w *world) {
				w.touch("consent")
				m := w.macOS("2.1.345", "e2e7c90ab5e3")
				w.procs(400,
					proc.Proc{Pid: 400, PPid: 380, Exe: m + "/claude"},
					proc.Proc{Pid: 380, PPid: 1, Exe: desktopHelper})
			},
			wantSurface: "desktop", wantKey: key, wantAction: ActionInstalled,
			wantCalls: []string{"install " + key},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			tt.setup(w)
			r := w.runHook()
			cli, _ := proc.FindCLI(w.table, hookPid)
			if r.Surface != tt.wantSurface || r.Key != tt.wantKey || r.Action != tt.wantAction || r.CLI != cli.Exe {
				t.Errorf("surface %q key %q action %q cli %q; want %q %q %q %q (step %q error %q)",
					r.Surface, r.Key, r.Action, r.CLI, tt.wantSurface, tt.wantKey, tt.wantAction, cli.Exe, r.Step, r.Error)
			}
			if r.Marker.Present != tt.wantPresent || r.Marker.Valid != tt.wantValid {
				t.Errorf("marker %+v; want present %v valid %v", r.Marker, tt.wantPresent, tt.wantValid)
			}
			if !reflect.DeepEqual(w.calls, tt.wantCalls) {
				t.Errorf("calls %q, want %q", w.calls, tt.wantCalls)
			}
			if r.Action != ActionFailed && (r.Step != "" || r.Error != "") {
				t.Errorf("step %q error %q on action %q", r.Step, r.Error, r.Action)
			}
		})
	}
}

// desktopWorld is a Desktop CLI started without a shim (pid 400), with consent given.
func desktopWorld(t *testing.T) (*world, string) {
	w := newWorld(t)
	w.touch("consent")
	m := w.macOS("2.1.345", "e2e7c90ab5e3")
	w.procs(400,
		proc.Proc{Pid: 400, PPid: 380, Exe: m + "/claude"},
		proc.Proc{Pid: 380, PPid: 1, Exe: "/Applications/Claude.app/Contents/MacOS/Claude"})
	return w, "2.1.345-e2e7c90ab5e3"
}

func TestReportFields(t *testing.T) {
	w, key := desktopWorld(t)
	w.recorded(key, testBuild)
	w.setMarker(400, testBuild)
	w.runHook()

	b, err := os.ReadFile(filepath.Join(w.dir, "state", "sessions", session+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	keys := func(m map[string]any) []string {
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		return ks
	}
	wantTop := []string{"v", "at", "build", "source", "surface", "cli", "key", "marker", "action", "step", "error", "ms"}
	if got := keys(raw); !sameSet(got, wantTop) {
		t.Errorf("report keys %q, want %q", got, wantTop)
	}
	if got := keys(raw["marker"].(map[string]any)); !sameSet(got, []string{"present", "state", "valid", "v", "schema", "pid", "build", "mode", "why", "sameDir"}) {
		t.Errorf("marker keys %q", got)
	}
	r, _ := w.report(session)
	if _, err := time.Parse(time.RFC3339, r.At); err != nil || !strings.HasSuffix(r.At, "Z") {
		t.Errorf("at %q is not RFC 3339 UTC", r.At)
	}
	want := MarkerReport{Present: true, State: marker.StateOurs, Valid: true, V: 1, Schema: 1, Pid: 400, Build: testBuild, Mode: "rewrite", Why: "ok", SameDir: r.Marker.SameDir}
	if r.V != 1 || r.Build != testBuild || r.Source != "startup" || r.Marker != want || r.Marker.SameDir == nil || !*r.Marker.SameDir ||
		r.Action != ActionNone || r.MS < 0 {
		t.Errorf("report %+v (marker %+v)", r, r.Marker)
	}
}

// fixtureObjects reads the strict-JSON objects plugin/hooks/testdata/hook-report.ts exports,
// by name: `export const NAME = {` up to a line holding only `}`.
func fixtureObjects(t *testing.T) map[string]map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "plugin", "hooks", "testdata", "hook-report.ts"))
	if err != nil {
		t.Fatal(err)
	}
	objs := map[string]map[string]any{}
	for _, m := range regexp.MustCompile(`(?ms)^export const (\w+) = (\{.*?^\})$`).FindAllSubmatch(b, -1) {
		var v map[string]any
		if err := json.Unmarshal(m[2], &v); err != nil {
			t.Fatalf("%s in hook-report.ts is not strict JSON: %v", m[1], err)
		}
		objs[string(m[1])] = v
	}
	return objs
}

// final#8: the mod's tests fed it reports the hook never wrote (a marker without v and
// schema, which the mod reads, and sameDir on a marker without dir). They now build every
// report from plugin/hooks/testdata/hook-report.ts, and this runs the hook and requires what
// it writes to be that fixture: the same keys, types and values, at, ms and cli aside.
func TestReportFixture(t *testing.T) {
	fx := fixtureObjects(t)
	want, none := fx["HOOK_REPORT"], fx["HOOK_MARKER_NONE"]
	if want == nil || none == nil {
		t.Fatalf("hook-report.ts lacks HOOK_REPORT or HOOK_MARKER_NONE: %v", fx)
	}
	written := func(w *world) map[string]any {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(w.dir, "state", "sessions", session+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"at", "ms", "cli"} {
			if _, ok := got[k]; !ok {
				t.Errorf("the report has no %s", k)
			}
			got[k] = want[k]
		}
		return got
	}

	w := newWorld(t)
	build.Version = want["build"].(string)
	pid := int(want["marker"].(map[string]any)["pid"].(float64))
	key := want["key"].(string)
	w.recorded(key, build.Version)
	w.procs(pid,
		proc.Proc{Pid: pid, PPid: 380, Exe: w.macOS("2.1.345", "e2e7c90ab5e3") + "/claude.real"},
		proc.Proc{Pid: 380, PPid: 1, Exe: "/Applications/Claude.app/Contents/MacOS/Claude"})
	w.setMarker(pid, build.Version)
	w.runHook()
	if got := written(w); !reflect.DeepEqual(got, want) {
		gb, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("the hook wrote\n%s\nhook-report.ts says\n%v", gb, want)
	}

	w2, _ := desktopWorld(t)
	os.Remove(filepath.Join(w2.dir, "consent"))
	w2.runHook()
	if got := written(w2)["marker"]; !reflect.DeepEqual(got, none) {
		t.Errorf("without a marker the hook wrote %v; hook-report.ts says %v", got, none)
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, x := range a {
		seen[x] = true
	}
	for _, x := range b {
		if !seen[x] {
			return false
		}
	}
	return true
}

func TestActions(t *testing.T) {
	tests := []struct {
		name       string
		setup      func(w *world, key string)
		wantAction string
		wantStep   string
		wantError  []string // substrings
		wantCalls  int
	}{
		{
			name:       "adopted install from an earlier tool is upgraded",
			setup:      func(w *world, key string) { w.state[key] = fakeInstall{adopted: true} },
			wantAction: ActionUpgraded, wantCalls: 1,
		},
		{
			name:       "lock held by another session",
			setup:      func(w *world, key string) { w.installErr = fmt.Errorf("lock %s: %w", key, install.ErrBusy) },
			wantAction: ActionBusy, wantStep: "install", wantError: []string{"another install holds the lock"}, wantCalls: 1,
		},
		{
			name: "install fails at a step; its output goes into the error",
			setup: func(w *world, key string) {
				w.installOut = "check original: ok\nback up: ok\npreflight: claude.staged --version\n"
				w.installErr = &install.StepError{Step: "preflight", Err: errors.New("claude.staged --version: exit status 1: dyld: missing symbol")}
			},
			wantAction: ActionFailed, wantStep: "preflight",
			wantError: []string{"dyld: missing symbol", "back up: ok", "--- output ---"}, wantCalls: 1,
		},
		{
			name:       "install fails without a step",
			setup:      func(w *world, key string) { w.installErr = errors.New("disk full") },
			wantAction: ActionFailed, wantStep: "install", wantError: []string{"disk full"}, wantCalls: 1,
		},
		{
			name: "own path unknown",
			setup: func(w *world, key string) {
				selfExe = func() (string, error) { return "", errors.New("no executable") }
			},
			wantAction: ActionFailed, wantStep: "self", wantError: []string{"no executable"},
		},
		{
			name:       "install finds nothing to do",
			setup:      func(w *world, key string) { w.installAction = ActionNone },
			wantAction: ActionNone, wantCalls: 1,
		},
		{
			name: "shim on disk already ours, this CLI started before the upgrade",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				w.desktopCLI()
				w.setMarker(400, oldBuild)
			},
			wantAction: ActionNone,
		},
		{
			name: "marker from a newer protocol is reported and left alone",
			setup: func(w *world, key string) {
				w.t.Setenv(marker.Env, "v=2;build=9.0.0+fffffff;pid=400;future=yes")
			},
			wantAction: ActionNone, wantError: []string{"v=2"},
		},
		{
			name:       "garbage marker counts as no marker",
			setup:      func(w *world, key string) { w.t.Setenv(marker.Env, "not a marker") },
			wantAction: ActionInstalled, wantCalls: 1,
		},
		{
			name: "config schema newer than this build",
			setup: func(w *world, key string) {
				os.WriteFile(filepath.Join(w.dir, "schema"), []byte("2\n"), 0o644)
			},
			wantAction: ActionNone, wantError: []string{"schema"},
		},
		{
			name: "panic inside a decision",
			setup: func(w *world, key string) {
				targetFor = func(string) (install.Target, bool) { panic("classifier exploded") }
			},
			wantAction: ActionFailed, wantStep: "classify", wantError: []string{"panic: classifier exploded"},
		},
		{
			name:       "process table broken above the hook",
			setup:      func(w *world, key string) { delete(w.table, 498) },
			wantAction: ActionFailed, wantStep: "find-cli", wantError: []string{"pid 498"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, key := desktopWorld(t)
			tt.setup(w, key)
			r := w.runHook()
			if r.Action != tt.wantAction || r.Step != tt.wantStep {
				t.Errorf("action %q step %q, want %q %q (error %q)", r.Action, r.Step, tt.wantAction, tt.wantStep, r.Error)
			}
			for _, s := range tt.wantError {
				if !strings.Contains(r.Error, s) {
					t.Errorf("error %q does not contain %q", r.Error, s)
				}
			}
			if len(tt.wantError) == 0 && r.Error != "" {
				t.Errorf("unexpected error %q", r.Error)
			}
			if len(w.calls) != tt.wantCalls {
				t.Errorf("calls %q, want %d", w.calls, tt.wantCalls)
			}
		})
	}
}

// TestOff: with `off` a Desktop session installs and upgrades nothing and says why in its
// report (contract#1: before v2 the hook returned without a report, and status blamed a
// hook that did not run).
func TestOff(t *testing.T) {
	t.Run("nothing installed", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.touch("off")
		r := w.runHook()
		if r.Action != ActionOff || r.Surface != install.KindDesktop || r.Key != key || len(w.calls) != 0 {
			t.Errorf("action %q surface %q key %q calls %q; want off, desktop, %s, none", r.Action, r.Surface, r.Key, w.calls, key)
		}
	})
	t.Run("older shim installed", func(t *testing.T) {
		w, key := desktopWorld(t)
		w.touch("off")
		w.recorded(key, oldBuild)
		w.desktopCLI()
		w.setMarker(400, oldBuild)
		if r := w.runHook(); r.Action != ActionOff || len(w.calls) != 0 {
			t.Errorf("action %q calls %q; want off and no upgrade", r.Action, w.calls)
		}
	})
	t.Run("terminal session", func(t *testing.T) {
		w := newWorld(t)
		w.touch("off")
		w.procs(400, proc.Proc{Pid: 400, PPid: 1, Exe: "/usr/local/bin/claude"})
		if r := w.runHook(); r.Surface != SurfaceOther || r.Action != ActionNone {
			t.Errorf("surface %q action %q; want other, none", r.Surface, r.Action)
		}
	})
}

func TestUninstall(t *testing.T) {
	const otherKey = "2.1.340-0123456789ab"
	tests := []struct {
		name         string
		setup        func(w *world, key string)
		wantAction   string
		wantCalls    []string
		wantFileKept bool
	}{
		{
			name: "restores this directory and keeps the request while another remains",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				w.recorded(otherKey, oldBuild)
				w.known[otherKey] = install.Target{Kind: install.KindDesktop, Key: otherKey}
			},
			wantAction: ActionUninstalled, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"}, wantFileKept: true,
		},
		{
			name:       "restores the last installed directory and deletes the request",
			setup:      func(w *world, key string) { w.recorded(key, testBuild) },
			wantAction: ActionUninstalled, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"},
		},
		{
			name:       "restores an adopted install",
			setup:      func(w *world, key string) { w.state[key] = fakeInstall{adopted: true} },
			wantAction: ActionUninstalled, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"},
		},
		{
			name:       "nothing installed here or anywhere: only the request goes",
			setup:      func(w *world, key string) {},
			wantAction: ActionNone,
		},
		{
			name: "nothing installed here, another still installed",
			setup: func(w *world, key string) {
				w.recorded(otherKey, oldBuild)
				w.known[otherKey] = install.Target{Kind: install.KindDesktop, Key: otherKey}
			},
			wantAction: ActionNone, wantFileKept: true,
		},
		{
			name: "runs even while this session goes through our current shim",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				w.setMarker(400, testBuild)
			},
			wantAction: ActionUninstalled, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"},
		},
		{
			name: "runs while off (hook#2)",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				w.desktopCLI()
				w.setMarker(400, testBuild)
				w.touch("off")
			},
			wantAction: ActionUninstalled, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"},
		},
		{
			name: "runs without consent",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				os.Remove(filepath.Join(w.dir, "consent"))
			},
			wantAction: ActionUninstalled, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"},
		},
		{
			name: "lock busy keeps the request",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				w.uninstallErr = install.ErrBusy
			},
			wantAction: ActionBusy, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"}, wantFileKept: true,
		},
		{
			name: "failed restore keeps the request",
			setup: func(w *world, key string) {
				w.recorded(key, testBuild)
				w.uninstallErr = &install.StepError{Step: "restore", Err: errors.New("hash mismatch")}
			},
			wantAction: ActionFailed, wantCalls: []string{"uninstall 2.1.345-e2e7c90ab5e3"}, wantFileKept: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, key := desktopWorld(t)
			w.touch("uninstall")
			os.MkdirAll(filepath.Join(w.dir, "state", "heal"), 0o755)
			os.WriteFile(healPath(key), []byte(`{"v":1,"freshInstalls":["2026-12-01T12:00:00Z"]}`), 0o644)
			tt.setup(w, key)
			r := w.runHook()
			if r.Action != tt.wantAction {
				t.Errorf("action %q, want %q (step %q error %q)", r.Action, tt.wantAction, r.Step, r.Error)
			}
			if !reflect.DeepEqual(w.calls, tt.wantCalls) {
				t.Errorf("calls %q, want %q", w.calls, tt.wantCalls)
			}
			if kept := w.exists("uninstall"); kept != tt.wantFileKept {
				t.Errorf("uninstall file kept = %v, want %v", kept, tt.wantFileKept)
			}
			if healed := w.exists("state", "heal", key+".json"); healed == (r.Action == ActionUninstalled) {
				t.Errorf("heal file present = %v after action %q", healed, r.Action)
			}
		})
	}
}

// TestGiveUp is design.md step 10: a third fresh install needed within 7 days of the
// first of the last three stops the hook; the window moves on with time.
func TestGiveUp(t *testing.T) {
	w, key := desktopWorld(t)
	const day = 24 * time.Hour
	first := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	w.clock = first
	undo := func() { delete(w.state, key) } // something restores the original behind our back

	steps := []struct {
		after time.Duration // since first
		want  string
	}{
		{0, ActionInstalled},
		{3 * day, ActionInstalled},
		{6 * day, ActionGaveUp}, // third within 7 days of the first
		{6*day + time.Hour, ActionGaveUp},
		{7*day + time.Hour, ActionInstalled}, // the first left the window; the second (day 3) is now the first of three
		{9 * day, ActionGaveUp},              // within 7 days of day 3
	}
	for i, s := range steps {
		w.clock = first.Add(s.after)
		r := w.runHook()
		if r.Action != s.want {
			t.Fatalf("session %d (day %.1f): action %q, want %q (error %q)", i+1, s.after.Hours()/24, r.Action, s.want, r.Error)
		}
		if s.want == ActionGaveUp && !strings.Contains(r.Error, healPath(key)) {
			t.Errorf("gave-up error %q does not name the file to delete", r.Error)
		}
		undo()
	}
	if len(w.calls) != 3 {
		t.Fatalf("install calls %q, want 3", w.calls)
	}

	// Deleting the heal file tries again at once.
	os.Remove(healPath(key))
	if r := w.runHook(); r.Action != ActionInstalled {
		t.Fatalf("after the heal file was deleted: action %q", r.Action)
	}

	// Upgrades are not fresh installs.
	before := loadHeal(key).FreshInstalls
	w.recorded(key, oldBuild)
	w.desktopCLI()
	w.setMarker(400, oldBuild)
	if r := w.runHook(); r.Action != ActionUpgraded {
		t.Fatalf("upgrade: action %q", r.Action)
	}
	if got := loadHeal(key).FreshInstalls; !reflect.DeepEqual(got, before) {
		t.Fatalf("an upgrade changed the fresh installs from %q to %q", before, got)
	}
}

func TestReportPruning(t *testing.T) {
	w, _ := desktopWorld(t)
	dir := filepath.Join(w.dir, "state", "sessions")
	os.MkdirAll(dir, 0o755)
	base := time.Now().Add(-time.Hour)
	const old = 205
	for i := range old {
		p := filepath.Join(dir, fmt.Sprintf("old-%03d.json", i))
		os.WriteFile(p, []byte("{}"), 0o644)
		mt := base.Add(time.Duration(i) * time.Second) // old-000 is the oldest
		os.Chtimes(p, mt, mt)
	}
	os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, ".x.json.123.tmp"), nil, 0o644)

	w.runHook()

	entries, _ := os.ReadDir(dir)
	var reports []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			reports = append(reports, e.Name())
		}
	}
	if len(reports) != keepReports {
		t.Fatalf("%d reports kept, want %d", len(reports), keepReports)
	}
	for i := range old {
		name := fmt.Sprintf("old-%03d.json", i)
		_, err := os.Stat(filepath.Join(dir, name))
		if gone := err != nil; gone != (i < old+1-keepReports) {
			t.Errorf("%s removed = %v", name, gone)
		}
	}
	for _, keep := range []string{session + ".json", "notes.txt", ".x.json.123.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Errorf("%s: %v", keep, err)
		}
	}
}

func TestSessionIDs(t *testing.T) {
	tests := []struct {
		name, id string
		valid    bool
	}{
		{"uuid", session, true},
		{"128 characters", strings.Repeat("a", 128), true},
		{"letters digits dash underscore", "A-z_09", true},
		{"empty", "", false},
		{"parent directory", "../escape", false},
		{"slash", "a/b", false},
		{"dot", "a.b", false},
		{"space", "with space", false},
		{"129 characters", strings.Repeat("a", 129), false},
		{"non-ASCII letter", "caf\u00e9", false},
		{"leading dot", ".hidden", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _ := desktopWorld(t)
			run(strings.NewReader(hookInput(tt.id)))
			entries, _ := os.ReadDir(filepath.Join(w.dir, "state", "sessions"))
			if wrote := len(entries) == 1; wrote != tt.valid {
				t.Errorf("report written = %v, want %v (%d entries)", wrote, tt.valid, len(entries))
			}
			if _, err := os.Stat(filepath.Join(w.dir, "state", "escape.json")); err == nil {
				t.Error("report escaped the sessions directory")
			}
			if len(w.calls) != 1 {
				t.Errorf("the decision must not depend on the session id: calls %q", w.calls)
			}
		})
	}
}

func TestReadInput(t *testing.T) {
	big := `{"session_id":"x","pad":"` + strings.Repeat("a", maxInput) + `"}`
	tests := []struct {
		name    string
		r       func() io.Reader
		want    input
		wantErr bool
	}{
		{"complete object", func() io.Reader { return strings.NewReader(hookInput("s1")) }, input{"s1", "startup"}, false},
		{"object on a pipe that stays open", func() io.Reader {
			pr, pw := io.Pipe()
			go pw.Write([]byte(hookInput("s2")))
			return pr
		}, input{"s2", "startup"}, false},
		{"stuck pipe", func() io.Reader { pr, _ := io.Pipe(); return pr }, input{}, true},
		{"larger than 1 MiB", func() io.Reader { return strings.NewReader(big) }, input{}, true},
		{"not JSON", func() io.Reader { return strings.NewReader("hello") }, input{}, true},
		{"empty", func() io.Reader { return strings.NewReader("") }, input{}, true},
		{"no reader", func() io.Reader { return nil }, input{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			got, err := readInput(tt.r(), 100*time.Millisecond)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("readInput = %+v, %v; want %+v, error %v", got, err, tt.want, tt.wantErr)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("took %v", d)
			}
		})
	}
}

func TestStuckStdinDoesNotHold(t *testing.T) {
	w, _ := desktopWorld(t)
	defer func(d time.Duration) { inputTimeout = d }(inputTimeout)
	inputTimeout = 50 * time.Millisecond
	pr, pw := io.Pipe()
	defer pw.Close()
	start := time.Now()
	run(pr)
	if d := time.Since(start); d > time.Second {
		t.Errorf("run took %v with a stuck stdin", d)
	}
	if entries, _ := os.ReadDir(filepath.Join(w.dir, "state", "sessions")); len(entries) != 0 {
		t.Errorf("report written without a session id")
	}
}

func TestTailBuffer(t *testing.T) {
	var b tailBuffer
	for i := range 5000 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	got := string(b.Bytes())
	if len(got) > maxPart || !strings.HasSuffix(got, "line 4999\n") {
		t.Errorf("tail is %d bytes ending %q", len(got), got[max(0, len(got)-20):])
	}
}

// TestRealClassifier runs the chains' executable paths through install.TargetForCLI, so a
// disagreement between the fake classifier above and the real one shows up here.
func TestRealClassifier(t *testing.T) {
	w := newWorld(t)
	desktop := w.macOS("2.1.345", "e2e7c90ab5e3") + "/claude.real"
	if _, ok := install.TargetForCLI(desktop); !ok {
		t.Skip("install.TargetForCLI is still a stub")
	}
	for _, exe := range []string{
		desktop,
		w.macOS("2.1.345", "e2e7c90ab5e3") + "/claude",
		w.ccdCLI("2.1.345"),
		w.ccdCLI("2.1.345.real"),
		"/usr/local/bin/claude",
		"/opt/test/.vscode/extensions/anthropic.claude-code-2.1.345-darwin-arm64/resources/native-binary/claude",
		"/opt/test/claude.app/Contents/MacOS/claude",
		// Desktop's shape outside Desktop's own directory is not Desktop (final#5).
		"/opt/test/claude-code/2.1.345/e2e7c90ab5e3/claude.app/Contents/MacOS/claude.real",
		filepath.Join(w.home, "Library", "Application Support", "Claude-beta", "claude-code", "2.1.345", "e2e7c90ab5e3",
			"claude.app", "Contents", "MacOS", "claude"),
	} {
		real, realOK := install.TargetForCLI(exe)
		fake, fakeOK := w.classify(exe)
		if realOK != fakeOK || real.Kind != fake.Kind || real.Key != fake.Key || real.Exe != fake.Exe {
			t.Errorf("%s: real %+v %v, fake %+v %v", exe, real, realOK, fake, fakeOK)
		}
	}
}

// BenchmarkOtherPath is the hook in-process on this machine's real process table: the
// test binary's parent is the go command, which classifies as "other".
func BenchmarkOtherPath(b *testing.B) {
	b.Setenv("SOUFFLEUR_DIR", b.TempDir())
	b.Setenv("HOME", b.TempDir())
	b.Setenv(marker.Env, "")
	in := hookInput(session)
	for b.Loop() {
		run(strings.NewReader(in))
	}
}

func TestErrorSizeBounded(t *testing.T) {
	t.Run("long message and long output", func(t *testing.T) {
		w, _ := desktopWorld(t)
		w.installOut = strings.Repeat("step output\n", 2000) + "last line of output\n"
		w.installErr = &install.StepError{Step: "seal", Err: errors.New(strings.Repeat("x", 20000) + " the cause")}
		r := w.runHook()
		if len(r.Error) > 2*maxPart+64 {
			t.Errorf("error is %d bytes", len(r.Error))
		}
		for _, s := range []string{"the cause", "last line of output"} {
			if !strings.Contains(r.Error, s) {
				t.Errorf("error lost %q", s)
			}
		}
	})
	t.Run("panic with a long value", func(t *testing.T) {
		w, _ := desktopWorld(t)
		targetFor = func(string) (install.Target, bool) { panic(strings.Repeat("p", 20000)) }
		r := w.runHook()
		if !strings.HasPrefix(r.Error, "panic: ") || len(r.Error) > 2*maxPart+64 || !strings.Contains(r.Error, "goroutine") {
			t.Errorf("panic error is %d bytes and starts %q", len(r.Error), r.Error[:min(40, len(r.Error))])
		}
	})
}
