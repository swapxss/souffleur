package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

// Where Desktop keeps its CLIs. Variables so tests can point discovery into a temporary
// directory; by default both follow $HOME.
var (
	desktopRoot = func() string {
		return filepath.Join(config.HomeDir(), "Library", "Application Support", "Claude", "claude-code")
	}
	sshRoot = func() string {
		return filepath.Join(config.HomeDir(), ".claude", "remote", "ccd-cli")
	}

	// Desktop installs its CLI only on macOS; it copies one to ~/.claude/remote/ccd-cli only
	// on the Linux hosts it connects to over SSH.
	scanDesktop = runtime.GOOS == "darwin"
	scanSSH     = runtime.GOOS == "linux"
)

// Suffixes of the files an install creates next to the CLI.
const (
	realSuffix   = ".real"
	stagedSuffix = ".staged"
	recordSuffix = ".souffleur.json" // F.souffleur.json on an SSH host
	recordName   = ".souffleur.json" // <root>/.souffleur.json for Desktop
)

// A key ends up in file names under state/, so it must be one plain path element.
var keyPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func targetForCLI(exe string) (Target, bool) {
	if !filepath.IsAbs(exe) {
		return Target{}, false
	}
	exe = filepath.Clean(exe)
	if t, ok := desktopTarget(exe); ok {
		return t, true
	}
	return sshTarget(exe)
}

// desktopTarget matches .../claude-code/<version>/<hash>/claude.app/Contents/MacOS/claude
// (or claude.real). It goes by shape rather than by desktopRoot, because the hook
// classifies whatever path the process table gives it.
func desktopTarget(exe string) (Target, bool) {
	base := filepath.Base(exe)
	if base != "claude" && base != "claude"+realSuffix {
		return Target{}, false
	}
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	app := filepath.Dir(contents)
	root := filepath.Dir(app)
	versionDir := filepath.Dir(root)
	if filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" ||
		filepath.Base(app) != "claude.app" || filepath.Base(filepath.Dir(versionDir)) != "claude-code" {
		return Target{}, false
	}
	version, hash := filepath.Base(versionDir), filepath.Base(root)
	if !keyPart.MatchString(version) || !keyPart.MatchString(hash) {
		return Target{}, false
	}
	return Target{
		Kind: KindDesktop,
		Key:  version + "-" + hash,
		Root: root,
		App:  app,
		Exe:  filepath.Join(macos, "claude"),
	}, true
}

// sshTarget matches $HOME/.claude/remote/ccd-cli/<name> (or <name>.real). Unlike the
// Desktop layout the directory is fixed, so anything elsewhere is not a target.
func sshTarget(exe string) (Target, bool) {
	dir := filepath.Dir(exe)
	if dir != filepath.Clean(sshRoot()) {
		return Target{}, false
	}
	name := strings.TrimSuffix(filepath.Base(exe), realSuffix)
	if !keyPart.MatchString(name) || ownFileName(name) {
		return Target{}, false
	}
	return Target{Kind: KindSSH, Key: name, Root: dir, Exe: filepath.Join(dir, name)}, true
}

// ownFileName reports whether name is one of the files an install puts beside an SSH
// host's CLI, which are never CLIs themselves.
func ownFileName(name string) bool {
	return strings.HasSuffix(name, realSuffix) || strings.HasSuffix(name, stagedSuffix) ||
		strings.HasSuffix(name, recordSuffix)
}

func discover() []Target {
	var ts []Target
	if scanDesktop {
		ts = append(ts, discoverDesktop(desktopRoot())...)
	}
	if scanSSH {
		ts = append(ts, discoverSSH(sshRoot())...)
	}
	return ts
}

func discoverDesktop(root string) []Target {
	var ts []Target
	versions, _ := os.ReadDir(root)
	for _, v := range versions {
		if !v.IsDir() {
			continue
		}
		hashes, _ := os.ReadDir(filepath.Join(root, v.Name()))
		for _, h := range hashes {
			if !h.IsDir() {
				continue
			}
			exe := filepath.Join(root, v.Name(), h.Name(), "claude.app", "Contents", "MacOS", "claude")
			// A version Desktop is still unpacking has neither file yet.
			if _, err := os.Lstat(exe); err != nil && !isRegular(exe+realSuffix) {
				continue
			}
			if t, ok := desktopTarget(exe); ok {
				ts = append(ts, t)
			}
		}
	}
	return ts
}

func discoverSSH(root string) []Target {
	var ts []Target
	seen := map[string]bool{}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		// F.real alone still names F: an interrupted uninstall can leave only that.
		t, ok := sshTarget(filepath.Join(root, e.Name()))
		if ok && !seen[t.Key] {
			seen[t.Key] = true
			ts = append(ts, t)
		}
	}
	return ts
}

func (t Target) realPath() string       { return t.Exe + realSuffix }
func (t Target) stagedPath() string     { return t.Exe + stagedSuffix }
func (t Target) realStagedPath() string { return t.Exe + realSuffix + stagedSuffix }

func (t Target) recordPath() string {
	if t.Kind == KindSSH {
		return t.Exe + recordSuffix
	}
	return filepath.Join(t.Root, recordName)
}

func (t Target) installed() (Record, bool, bool) {
	rec, err := readRecord(t.recordPath())
	hasReal := isRegular(t.realPath())
	switch {
	case err == nil && (hasReal || !looksOriginal(t.Exe)):
		return rec, true, false
	case err == nil:
		// A record beside an original-sized CLI and no real one: the directory was put back
		// under the record (Desktop restoring its bundle). Nothing of ours is in effect, so
		// report it as not installed; a fresh install overwrites the stale record.
		return Record{}, false, false
	}
	return Record{}, false, hasReal
}

// looksOriginal reports whether path is a regular file large enough to be a real CLI
// rather than the shim.
func looksOriginal(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() > minOriginalSize
}

// dropStaleRecord removes a record that installed() reported as stale.
func dropStaleRecord(t Target) (string, error) {
	if _, err := os.Lstat(t.recordPath()); err != nil {
		return "", nil
	}
	if err := os.Remove(t.recordPath()); err != nil {
		return "", err
	}
	return "removed the stale " + t.recordPath() + "; ", nil
}

func readRecord(path string) (Record, error) {
	var rec Record
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, fmt.Errorf("read %s: %w", path, err)
	}
	if rec.Build == "" {
		return rec, fmt.Errorf("read %s: no build", path)
	}
	return rec, nil
}

// writeRecord replaces the record in one rename, so a reader never sees half of it.
func writeRecord(path string, rec Record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o644)
}

func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + stagedSuffix
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func isRegular(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// removeIfExists removes path and treats "already gone" as success.
func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
