package install

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/swapxss/souffleur/internal/config"
)

// selfExe is the path of this binary, the shim that install copies. A variable so tests can
// hand in a stand-in.
var selfExe = func() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

const appManagementHint = `hint: macOS refused to write into the Desktop app's files. Changing them needs the
      App Management permission. A command started from a Code session in the Claude
      Desktop app has it; a terminal has it once you allow the terminal app under
      System Settings > Privacy & Security > App Management.
`

func mainCmd(op Op, args []string, stdout, stderr Writer) int {
	name := "install"
	if op == OpUninstall {
		name = "uninstall"
	}
	if len(args) > 1 {
		fmt.Fprintf(stderr, "usage: souffleur %s [path]\n", name)
		return 2
	}
	targets, code := chooseTargets(op, name, args, stdout, stderr)
	if len(targets) == 0 {
		return code
	}
	self := ""
	if op == OpInstall {
		var err error
		if self, err = selfExe(); err != nil {
			fmt.Fprintf(stderr, "souffleur install: find this binary: %v\n", err)
			return 1
		}
	}

	failed, hinted := false, false
	for i, t := range targets {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		var err error
		if op == OpInstall {
			_, err = Install(t, self, stdout)
		} else {
			err = Uninstall(t, stdout)
		}
		if err == nil {
			continue
		}
		failed = true
		fmt.Fprintf(stderr, "souffleur %s %s: %v\n", name, t.Key, err)
		if !hinted && runtime.GOOS == "darwin" && t.Kind == KindDesktop && permissionDenied(err) {
			fmt.Fprint(stderr, appManagementHint)
			hinted = true
		}
	}
	if op == OpUninstall && !failed && config.Exists("consent") {
		fmt.Fprintf(stdout, "\nnote: %s exists, so the next Desktop session installs the shim again;\n"+
			"      /souffleur desktop off stops that.\n", config.Path("consent"))
	}
	if failed {
		return 1
	}
	return 0
}

// chooseTargets turns the command line into targets: the one path given, or everything
// discovered (for uninstall, everything that holds something of ours, leftovers of an
// interrupted run included).
func chooseTargets(op Op, name string, args []string, stdout, stderr Writer) ([]Target, int) {
	if len(args) == 1 {
		t, err := resolveTarget(args[0])
		if err != nil {
			fmt.Fprintf(stderr, "souffleur %s: %v\n", name, err)
			return nil, 2
		}
		return []Target{t}, 0
	}
	var ts []Target
	for _, t := range discover() {
		// Uninstall takes every target with anything of ours in it, including a record or a
		// claude.real that no longer does anything, and staged files beside a clean CLI, which
		// doctor tells people to run uninstall for.
		if op == OpUninstall && t.inspect().state == stateClean && len(stagedFiles(t)) == 0 {
			continue
		}
		ts = append(ts, t)
	}
	if len(ts) > 0 {
		return ts, 0
	}
	if op == OpInstall {
		fmt.Fprintf(stderr, "souffleur install: no Desktop CLI found in %s\n", strings.Join(scannedRoots(), " or "))
		return nil, 1
	}
	fmt.Fprintln(stdout, "nothing installed")
	return nil, 0
}

// resolveTarget accepts a MacOS directory, a claude.app, a version directory, the CLI
// itself, or a file in the SSH host directory.
func resolveTarget(p string) (Target, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return Target{}, err
	}
	candidates := []string{
		abs,
		filepath.Join(abs, "claude"),
		filepath.Join(abs, "Contents", "MacOS", "claude"),
		filepath.Join(abs, "claude.app", "Contents", "MacOS", "claude"),
	}
	for _, c := range candidates {
		t, ok := targetForCLI(c)
		if !ok || t.Key == "" { // no Key: a fixed-path copy of a version that is gone
			continue
		}
		if _, err := os.Lstat(t.Exe); err == nil || isRegular(t.realPath()) {
			return t, nil
		}
	}
	return Target{}, fmt.Errorf("%s is not a Desktop CLI: give a %s directory, "+
		"its claude.app or claude.app/Contents/MacOS, or a file in %s", p, filepath.Join(desktopRoot(), "<version>", "<hash>"), sshRoot())
}

func scannedRoots() []string {
	var roots []string
	if scanDesktop {
		roots = append(roots, desktopRoot())
	}
	if scanSSH {
		roots = append(roots, sshRoot())
	}
	return roots
}
