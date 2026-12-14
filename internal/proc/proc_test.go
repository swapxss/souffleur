package proc

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"syscall"
	"testing"
)

const (
	desktopMacOS = "/opt/test/Library/Application Support/Claude/claude-code/2.1.345/e2e7c90ab5e3/claude.app/Contents/MacOS"
	terminalCLI  = "/usr/local/bin/claude"
)

// chain builds a table from (pid, ppid, exe) triples.
func chain(procs ...Proc) Map {
	m := Map{}
	for _, p := range procs {
		m[p.Pid] = p
	}
	return m
}

func TestFindCLI(t *testing.T) {
	tests := []struct {
		name    string
		table   Map
		start   int
		want    int // pid of the CLI; 0 means an error is expected
		wantErr error
	}{
		{
			name: "terminal claude through sh -c and launch.sh",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 498, "/bin/sh"},
				Proc{498, 400, "/bin/sh"},
				Proc{400, 300, terminalCLI},
				Proc{300, 1, "-zsh"},
				Proc{1, 0, "/sbin/launchd"},
			),
			start: 500, want: 400,
		},
		{
			name: "CLI is the direct parent",
			table: chain(
				Proc{500, 400, "/opt/plugin/dist/souffleur"},
				Proc{400, 1, terminalCLI},
			),
			start: 500, want: 400,
		},
		{
			name: "Desktop CLI spawned by the shim: the shim is not looked at",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 400, "/bin/sh"},
				Proc{400, 390, desktopMacOS + "/claude.real"},
				Proc{390, 380, desktopMacOS + "/claude"},
			),
			start: 500, want: 400,
		},
		{
			name: "terminal claude inside a Desktop session stops at the terminal claude",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 450, "/bin/sh"},
				Proc{450, 440, terminalCLI},
				Proc{440, 400, "/bin/zsh"},
				Proc{400, 390, desktopMacOS + "/claude.real"},
				Proc{390, 1, desktopMacOS + "/claude"},
			),
			start: 500, want: 450,
		},
		{
			name: "env, dash, bash, fish and busybox are skipped",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 498, "/usr/bin/env"},
				Proc{498, 497, "/usr/bin/dash"},
				Proc{497, 496, "/usr/bin/bash"},
				Proc{496, 495, "/usr/bin/fish"},
				Proc{495, 400, "/bin/busybox"},
				Proc{400, 1, "/home/user/.claude/remote/ccd-cli/2.1.345.real"},
			),
			start: 500, want: 400,
		},
		{
			name: "names that only look like shells are not skipped",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 1, "/opt/tools/My sh"},
			),
			start: 500, want: 499,
		},
		{
			name: "node running the npm CLI is the CLI",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 400, "/bin/sh"},
				Proc{400, 1, "/usr/local/bin/node"},
			),
			start: 500, want: 400,
		},
		{
			name: "only shells up to the top",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 0, "/bin/sh"},
			),
			start: 500,
		},
		{
			name: "a parent that vanished",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 498, "/bin/sh"},
			),
			start: 500, wantErr: ErrNotFound,
		},
		{
			name:  "start pid unknown",
			table: chain(Proc{400, 1, terminalCLI}),
			start: 500, wantErr: ErrNotFound,
		},
		{
			name: "a cycle of shells ends",
			table: chain(
				Proc{500, 499, "/opt/plugin/dist/souffleur"},
				Proc{499, 498, "/bin/sh"},
				Proc{498, 499, "/bin/sh"},
			),
			start: 500,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FindCLI(tt.table, tt.start)
			if tt.want == 0 {
				if err == nil {
					t.Fatalf("FindCLI = %+v, want an error", got)
				}
				if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
					t.Fatalf("FindCLI error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("FindCLI: %v", err)
			}
			if got != tt.table[tt.want] {
				t.Fatalf("FindCLI = %+v, want %+v", got, tt.table[tt.want])
			}
		})
	}
}

func TestIsShell(t *testing.T) {
	for exe, want := range map[string]bool{
		"/bin/sh": true, "sh": true, "-zsh": true, "/bin/zsh": true, "-bash": true,
		"/usr/bin/env": true, "/opt/homebrew/bin/fish": true, "/usr/bin/dash": true,
		"/bin/busybox":          true,
		"/usr/local/bin/claude": false, "/bin/shell": false, "/opt/x/zshrc": false,
		"": false, "/opt/tools/My sh": false,
	} {
		if got := isShell(exe); got != want {
			t.Errorf("isShell(%q) = %v, want %v", exe, got, want)
		}
	}
}

func TestParsePS(t *testing.T) {
	out := "    1     0 /sbin/launchd\n" +
		"  400   390 " + desktopMacOS + "/claude.real\n" +
		"  300     1 -zsh\r\n" +
		"\n" +
		"garbage line\n" +
		"  12 x /bin/sh\n" +
		"77\t66\t/opt/tab separated/bin\n"
	want := []Proc{
		{1, 0, "/sbin/launchd"},
		{400, 390, desktopMacOS + "/claude.real"},
		{300, 1, "-zsh"},
		{77, 66, "/opt/tab separated/bin"},
	}
	if got := parsePS([]byte(out)); !reflect.DeepEqual(got, want) {
		t.Fatalf("parsePS =\n%+v\nwant\n%+v", got, want)
	}
}

func TestReadProcfs(t *testing.T) {
	root := t.TempDir()
	mk := func(pid, stat, exe, cmdline string) {
		dir := filepath.Join(root, pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		if exe != "" {
			if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
				t.Fatal(err)
			}
		}
		if cmdline != "" {
			if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	ssh := "/home/user/.claude/remote/ccd-cli/2.1.345"
	mk("400", "400 (claude.real) S 390 400 1 0 -1 4194560 0 0", ssh+".real", "")
	mk("401", "401 (odd (name) here) R 1 401 1 0", ssh+" (deleted)", "")
	mk("402", "402 (node) S 7 402", "", "/usr/bin/node\x00cli.js\x00")
	mk("403", "403 no parens", "/bin/x", "")
	mk("404", "404 (kworker) S", "", "")

	tests := []struct {
		pid     int
		want    Proc
		wantErr bool
	}{
		{400, Proc{400, 390, ssh + ".real"}, false},
		{401, Proc{401, 1, ssh}, false},
		{402, Proc{402, 7, "/usr/bin/node"}, false},
		{403, Proc{}, true},
		{404, Proc{}, true},
		{405, Proc{}, true},
	}
	for _, tt := range tests {
		got, err := readProcfs(root, tt.pid)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("readProcfs(%d) = %+v, %v; want %+v, error %v", tt.pid, got, err, tt.want, tt.wantErr)
		}
	}
	if _, err := readProcfs(root, 405); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing pid: error %v, want ErrNotFound", err)
	}
}

// TestSystem reads this machine's table: the test binary's own entry comes from the
// process itself, its parent (the go command) from ps or /proc.
func TestSystem(t *testing.T) {
	tbl := System()
	self, err := tbl.Get(os.Getpid())
	if err != nil || self.PPid != os.Getppid() {
		t.Fatalf("Get(self) = %+v, %v; want ppid %d", self, err, os.Getppid())
	}
	parent, err := tbl.Get(os.Getppid())
	if err != nil {
		t.Fatalf("Get(parent): %v", err)
	}
	// On macOS Exe is argv[0], so a go command started from PATH shows as "go".
	if parent.Pid != os.Getppid() || parent.PPid <= 0 || parent.Exe == "" ||
		(runtime.GOOS == "linux" && !filepath.IsAbs(parent.Exe)) {
		t.Fatalf("Get(parent) = %+v; want pid %d, a parent and a name (absolute on Linux)", parent, os.Getppid())
	}
	again, _ := tbl.Get(os.Getppid())
	if again != parent {
		t.Fatalf("cached lookup changed: %+v then %+v", parent, again)
	}
	if _, err := FindCLI(tbl, os.Getpid()); err != nil {
		t.Fatalf("FindCLI on the real table: %v", err)
	}
}

func TestLookupMissing(t *testing.T) {
	// The highest pid on macOS is 99998 and Linux defaults are far lower; find one that
	// is free right now.
	for pid := 99990; pid > 99900; pid-- {
		if syscall.Kill(pid, 0) != syscall.ESRCH {
			continue
		}
		if _, err := lookup(pid); !errors.Is(err, ErrNotFound) {
			t.Fatalf("lookup(%d): %v, want ErrNotFound", pid, err)
		}
		return
	}
	t.Skip("no free pid found")
}

func BenchmarkFindCLISystem(b *testing.B) {
	for b.Loop() {
		if _, err := FindCLI(System(), os.Getpid()); err != nil {
			b.Fatal(err)
		}
	}
}
