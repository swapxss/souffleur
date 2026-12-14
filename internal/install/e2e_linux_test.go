//go:build linux

package install

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fakeCLIEnv = "SOUFFLEUR_TEST_FAKE_CLI"

// A copy of this test binary stands in for the real CLI: started with fakeCLIEnv set it
// answers --version and exits before the test framework sees its arguments.
func init() {
	if os.Getenv(fakeCLIEnv) == "1" {
		fmt.Println("9.9.9 (Fake CLI)")
		os.Exit(0)
	}
}

// TestEndToEndOnALinuxHost runs the rename layout with the real cp, a real hard link for
// the preflight and real processes, then requires the file to come back byte for byte.
func TestEndToEndOnALinuxHost(t *testing.T) {
	if testing.Short() {
		t.Skip("runs real processes")
	}
	home, _ := sandbox(t)
	runTool = execTool
	// The stand-in CLI is this test binary, megabytes; the shim is a short script. The limit
	// sits between them, as 50 MB sits between the shim and Desktop's CLI.
	minOriginalSize = 1024
	t.Setenv(fakeCLIEnv, "1") // inherited by the preflight and by the shim's exec

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(home, ".claude", "remote", "ccd-cli", "2.1.345-0123456789ab")
	write(t, cli, readFile(t, self), 0o750)
	// The shim's rule for an SSH host: the real CLI is its own path plus ".real".
	shim := filepath.Join(home, "bin", "souffleur")
	write(t, shim, "#!/bin/sh\nexec \"$0.real\" \"$@\"\n", 0o755)
	root := filepath.Dir(cli)
	before := snapshot(t, root)

	targets := Discover()
	if len(targets) != 1 || targets[0].Exe != cli {
		t.Fatalf("Discover() = %+v", targets)
	}
	tg := targets[0]
	var out bytes.Buffer
	if action, err := Install(tg, shim, &out); err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	t.Logf("install:\n%s", out.String())
	if !strings.Contains(out.String(), "preflight    9.9.9 (Fake CLI)") {
		t.Errorf("the preflight did not reach the real CLI:\n%s", out.String())
	}
	got, err := exec.Command(cli, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(got), "9.9.9 (Fake CLI)") {
		t.Errorf("%s --version through the shim = %q, %v", cli, got, err)
	}
	if readFile(t, tg.realPath()) != readFile(t, self) {
		t.Error("F.real is not byte-identical to the original")
	}

	var doc bytes.Buffer
	if code := Doctor(&doc); code != 0 {
		t.Errorf("doctor exit %d:\n%s", code, doc.String())
	}

	out.Reset()
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	sameTree(t, "after uninstall", before, snapshot(t, root))
}
