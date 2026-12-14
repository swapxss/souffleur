//go:build darwin

package install

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
)

// A stand-in for Desktop's CLI: answers --version like the real one.
const fakeOriginalSource = `package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("9.9.9 (Fake CLI)")
		return
	}
	fmt.Println("fake cli")
}
`

// A stand-in for the shim: finds the real CLI the way the shim does and execs it.
const fakeShimSource = `package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func main() {
	self, err := os.Executable()
	if err != nil {
		os.Exit(126)
	}
	target := filepath.Join(filepath.Dir(self), "claude.real")
	if _, err := os.Stat(self + ".real"); err == nil {
		target = self + ".real"
	}
	err = syscall.Exec(target, append([]string{target}, os.Args[1:]...), os.Environ())
	os.Stderr.WriteString("exec " + target + ": " + err.Error() + "\n")
	os.Exit(127)
}
`

const e2eEntitlements = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>com.apple.security.cs.allow-jit</key><true/>
	<key>com.apple.security.cs.allow-unsigned-executable-memory</key><true/>
</dict>
</plist>
`

const e2eInfoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key><string>claude</string>
	<key>CFBundleIdentifier</key><string>com.example.fake-cli</string>
	<key>CFBundlePackageType</key><string>APPL</string>
	<key>CFBundleShortVersionString</key><string>9.9.9</string>
</dict>
</plist>
`

// TestEndToEndOnARealBundle is acceptance test E7: install into a bundle signed by the
// real codesign, check the seal and that the CLI still starts through the shim, upgrade,
// uninstall, and require every file to be byte-identical to before.
func TestEndToEndOnARealBundle(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles two programs and signs them with the real codesign")
	}
	// Build before sandbox() moves HOME, so the build cache is the warm one.
	work := t.TempDir()
	original := buildProgram(t, work, "original", fakeOriginalSource)
	shim := buildProgram(t, work, "shim", fakeShimSource)

	home, _ := sandbox(t)
	runTool = execTool
	minOriginalSize = 1

	ent := filepath.Join(work, "entitlements.plist")
	write(t, ent, e2eEntitlements, 0o644)
	root := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code", "9.9.9", "abcdef012345")
	app := filepath.Join(root, "claude.app")
	write(t, filepath.Join(app, "Contents", "Info.plist"), e2eInfoPlist, 0o644)
	exe := filepath.Join(app, "Contents", "MacOS", "claude")
	write(t, exe, readFile(t, original), 0o755)
	mustRun(t, codesignTool, "-f", "-s", "-", "--options", "runtime", "--entitlements", ent, exe)
	mustRun(t, codesignTool, "-f", "-s", "-", "--options", "runtime", "--entitlements", ent, app)
	mustRun(t, codesignTool, "-v", "--deep", "--strict", app)
	before := snapshot(t, root)

	targets := Discover()
	if len(targets) != 1 || targets[0].Exe != exe {
		t.Fatalf("Discover() = %+v", targets)
	}
	tg := targets[0]

	var out bytes.Buffer
	if action, err := Install(tg, shim, &out); err != nil || action != actionInstalled {
		t.Fatalf("Install = %q, %v\n%s", action, err, out.String())
	}
	t.Logf("install:\n%s", out.String())
	checkInstalled(t, tg)

	var doc bytes.Buffer
	if code := Doctor(&doc); code != 0 {
		t.Errorf("doctor on a fresh install exit %d:\n%s", code, doc.String())
	}

	build.Version = "2.0.0+e2e"
	out.Reset()
	if action, err := Install(tg, shim, &out); err != nil || action != actionUpgraded {
		t.Fatalf("upgrade = %q, %v\n%s", action, err, out.String())
	}
	checkInstalled(t, tg)

	out.Reset()
	if err := Uninstall(tg, &out); err != nil {
		t.Fatalf("Uninstall: %v\n%s", err, out.String())
	}
	t.Logf("uninstall:\n%s", out.String())
	sameTree(t, "after uninstall", before, snapshot(t, root))
	mustRun(t, codesignTool, "-v", "--deep", "--strict", app)
	if got := mustRun(t, exe, "--version"); !strings.Contains(got, "9.9.9 (Fake CLI)") {
		t.Errorf("restored CLI --version = %q", got)
	}

	// A failure after the real codesign has re-sealed the bundle: rollback must bring back
	// the original signature bytes too.
	stepHook = failHookAt("record")
	out.Reset()
	if _, err := Install(tg, shim, &out); err == nil || stepOf(t, err) != "record" {
		t.Fatalf("Install with a failing record step = %v\n%s", err, out.String())
	}
	sameTree(t, "after rollback", before, snapshot(t, root))
	mustRun(t, codesignTool, "-v", "--deep", "--strict", app)
}

// codesign -d -v prints the flags as, for example, "flags=0x10002(adhoc,runtime)".
var hardenedRuntime = regexp.MustCompile(`flags=0x[0-9a-f]+\([^)]*\bruntime\b`)

func checkInstalled(t *testing.T, tg Target) {
	t.Helper()
	mustRun(t, codesignTool, "-v", "--deep", "--strict", tg.App)
	if got := mustRun(t, tg.Exe, "--version"); !strings.Contains(got, "9.9.9 (Fake CLI)") {
		t.Errorf("claude --version through the shim = %q", got)
	}
	for _, p := range []string{tg.Exe, tg.realPath()} {
		if got := mustRun(t, codesignTool, "-d", "--entitlements", "-", "--xml", p); !strings.Contains(got, "com.apple.security.cs.allow-jit") {
			t.Errorf("%s lost its entitlements: %s", p, got)
		}
		if got := mustRun(t, codesignTool, "-d", "-v", p); !hardenedRuntime.MatchString(got) {
			t.Errorf("%s is not signed with the hardened runtime: %s", p, got)
		}
	}
}

// mustRun runs a command and returns stdout and stderr together; failure ends the test.
func mustRun(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", commandLine(name, args), err, out)
	}
	return string(out)
}

func buildProgram(t *testing.T, work, name, source string) string {
	t.Helper()
	dir := filepath.Join(work, name+"-src")
	write(t, filepath.Join(dir, "main.go"), source, 0o644)
	goTool, err := exec.LookPath("go") // go test puts its own GOROOT/bin first in PATH
	if err != nil {
		t.Skipf("no go command to build the stand-ins: %v", err)
	}
	out := filepath.Join(work, name)
	cmd := exec.Command(goTool, "build", "-o", out, "main.go")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOTELEMETRY=off", "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, b)
	}
	return out
}
