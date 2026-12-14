package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/swapxss/souffleur/internal/config"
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
	lockSuffix   = ".souffleur.lock" // F.souffleur.lock on an SSH host
	lockName     = ".souffleur.lock" // <root>/.souffleur.lock for Desktop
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

// desktopTarget matches desktopRoot()/<version>/<hash>/claude.app/Contents/MacOS/claude (or
// claude.real). The shape alone is not enough: PruneBackups keeps a backup only while its key
// names a version directory under desktopRoot(), so a target anywhere else would lose its
// backup at the next Desktop session. The claude-code directory is compared with desktopRoot()
// as a file when the spellings differ (a $HOME reached through a symlink, /var against
// /private/var), and the target is always spelled under desktopRoot(), as Discover spells it,
// so both spellings name the same record and lock.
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
	cc := filepath.Clean(desktopRoot())
	if dir := filepath.Dir(versionDir); dir != cc && !sameDir(dir, cc) {
		return Target{}, false
	}
	root = filepath.Join(cc, version, hash)
	app = filepath.Join(root, "claude.app")
	return Target{
		Kind: KindDesktop,
		Key:  version + "-" + hash,
		Root: root,
		App:  app,
		Exe:  filepath.Join(app, "Contents", "MacOS", "claude"),
	}, true
}

// sshTarget matches $HOME/.claude/remote/ccd-cli/<name> (or <name>.real). Unlike the
// Desktop layout the directory is fixed, so anything elsewhere is not a target. On Linux the
// hook gets the executable from /proc/<pid>/exe, which the kernel reports with every
// symlink resolved, so a $HOME or ~/.claude that is a symlink must still match: the
// directories are compared as files when their spellings differ. The target is always
// spelled under sshRoot(), as Discover spells it, so both spellings name the same record
// and lock.
func sshTarget(exe string) (Target, bool) {
	name := strings.TrimSuffix(filepath.Base(exe), realSuffix)
	if !keyPart.MatchString(name) || ownFileName(name) {
		return Target{}, false
	}
	root := filepath.Clean(sshRoot())
	if dir := filepath.Dir(exe); dir != root && !sameDir(dir, root) {
		return Target{}, false
	}
	return Target{Kind: KindSSH, Key: name, Root: root, Exe: filepath.Join(root, name)}, true
}

// sameDir reports whether a and b are the same existing directory.
func sameDir(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && fa.IsDir() && os.SameFile(fa, fb)
}

// ownFileName reports whether name is one of the files an install puts beside an SSH
// host's CLI, which are never CLIs themselves.
func ownFileName(name string) bool {
	return strings.HasSuffix(name, realSuffix) || strings.HasSuffix(name, stagedSuffix) ||
		strings.HasSuffix(name, recordSuffix) || strings.HasSuffix(name, lockSuffix)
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
	ts, _, _ := scanDesktopRoot(root)
	return ts
}

// scanDesktopRoot lists the targets under Desktop's claude-code directory. keys holds the
// key of every <version>/<hash> directory, with a CLI in it or not, so a version still
// unpacking or half deleted counts as present. ok is false when root, or a directory in it,
// could not be read for any reason other than being gone: PruneBackups then keeps every
// backup rather than guess.
func scanDesktopRoot(root string) (ts []Target, keys map[string]bool, ok bool) {
	keys = map[string]bool{}
	versions, err := os.ReadDir(root)
	if err != nil {
		return nil, keys, false
	}
	ok = true
	for _, v := range versions {
		vdir := filepath.Join(root, v.Name())
		if !isDirEntry(vdir, v) {
			continue
		}
		hashes, err := os.ReadDir(vdir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				ok = false
			}
			continue
		}
		for _, h := range hashes {
			if !isDirEntry(filepath.Join(vdir, h.Name()), h) {
				continue
			}
			keys[v.Name()+"-"+h.Name()] = true
			exe := filepath.Join(vdir, h.Name(), "claude.app", "Contents", "MacOS", "claude")
			// A version Desktop is still unpacking has neither file yet.
			if _, err := os.Lstat(exe); err != nil && !isRegular(exe+realSuffix) {
				continue
			}
			if t, found := desktopTarget(exe); found {
				ts = append(ts, t)
			}
		}
	}
	return ts, keys, ok
}

// isDirEntry reports whether e is a directory, following a symlink: Desktop makes plain
// directories, but a link would otherwise hide a version from discovery and expose its
// backup to pruning.
func isDirEntry(path string, e fs.DirEntry) bool {
	if e.IsDir() {
		return true
	}
	if e.Type()&fs.ModeSymlink == 0 {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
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

// state is what a version directory holds, as install and uninstall see it
// (docs/design.md, "Installed").
type state int

const (
	// stateClean: no record and no real CLI beside the CLI. Nothing of ours.
	stateClean state = iota
	// stateInstalled: a readable record, the real CLI, and a shim-sized CLI.
	stateInstalled
	// stateAdopted: the real CLI and a shim-sized CLI without a (readable) record: an earlier
	// tool's install, or one of ours that stopped before writing its record.
	stateAdopted
	// statePutBack: a record or a real CLI beside an original-sized CLI. Something put the
	// original back (Desktop, another tool, an interrupted restore); the shim is not in
	// effect and install recovers it.
	statePutBack
	// stateBroken: a shim-sized CLI without the real CLI beside it, with or without a record;
	// or a record or a real CLI with no CLI at all. Desktop cannot start it (a shim without its
	// real CLI exits 127); install refuses it at check, uninstall restores it from the backup.
	stateBroken
)

// found is one look at a target.
type found struct {
	state  state
	rec    Record // the record, when it could be read
	recOK  bool   // the record could be read
	hasRec bool   // a record file is there, readable or not
	real   bool   // claude.real (F.real) is a regular file
	cli    string // "original", "shim" or "missing": what sits at claude (F)
}

func (t Target) inspect() found {
	var f found
	var err error
	f.rec, err = readRecord(t.recordPath())
	f.recOK = err == nil
	if !f.recOK {
		f.rec = Record{}
	}
	_, statErr := os.Lstat(t.recordPath())
	f.hasRec = statErr == nil
	f.real = isRegular(t.realPath())
	switch {
	case looksOriginal(t.Exe):
		f.cli = "original"
	case isRegular(t.Exe):
		f.cli = "shim"
	default:
		f.cli = "missing"
	}
	switch {
	case f.cli == "shim" && !f.real:
		// Checked before "clean": without a record this is still no CLI Desktop can start, and
		// reading it as clean would make uninstall say "nothing installed" and status and doctor
		// call it fine.
		f.state = stateBroken
	case !f.hasRec && !f.real:
		f.state = stateClean
	case f.cli == "original":
		f.state = statePutBack
	case f.cli == "shim" && f.real && f.recOK:
		f.state = stateInstalled
	case f.cli == "shim" && f.real:
		f.state = stateAdopted
	default:
		f.state = stateBroken
	}
	return f
}

func (t Target) installed() (Record, bool, bool) {
	f := t.inspect()
	switch f.state {
	case stateInstalled:
		return f.rec, true, false
	case stateAdopted:
		return Record{}, false, true
	}
	return Record{}, false, false
}

// brokenError explains a broken target and what to run.
func brokenError(t Target, f found) error {
	exe, real := filepath.Base(t.Exe), filepath.Base(t.realPath())
	var what string
	switch {
	case f.real:
		what = fmt.Sprintf("%s is missing although %s is there", exe, real)
	case f.cli == "missing":
		what = fmt.Sprintf("%s and %s are both missing", exe, real)
	case f.hasRec:
		what = fmt.Sprintf("%s is missing although %s says the shim is installed", real, filepath.Base(t.recordPath()))
	default:
		what = fmt.Sprintf("%s is missing beside a %s too small to be the CLI (a shim without its real CLI)", real, exe)
	}
	return fmt.Errorf("%s (%s): Desktop cannot start this CLI; run souffleur uninstall", what, filepath.Dir(t.Exe))
}

// looksOriginal reports whether path is a regular file large enough to be a real CLI
// rather than the shim.
func looksOriginal(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() > minOriginalSize
}

// healPath is the hook's back-off state for one version directory (internal/hook/heal.go
// writes it). Uninstall removes it, so a person's own uninstall starts the count afresh.
func healPath(key string) string { return config.Path("state", "heal", key+".json") }

func readRecord(path string) (Record, error) {
	var rec Record
	b, err := readSmall(path)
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

// readSmall reads a record, a manifest or a report through config.ReadFile, so a FIFO or a
// device put in its place cannot hang the hook. A missing file keeps its own error, which
// callers print.
func readSmall(path string) ([]byte, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	b, ok := config.ReadFile(path)
	if !ok {
		return nil, fmt.Errorf("read %s: not a regular file, or larger than %d bytes", path, config.MaxFile)
	}
	return b, nil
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
