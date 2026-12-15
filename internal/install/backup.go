package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/swapxss/souffleur/internal/config"
)

// manifest describes a bundle byte for byte: what install replaced and uninstall restores.
type manifest struct {
	V       int     `json:"v"`
	Key     string  `json:"key"`
	App     string  `json:"app"`
	TakenAt string  `json:"takenAt"`
	Entries []entry `json:"entries"`
}

// entry is one path inside the bundle, relative to claude.app and slash-separated.
type entry struct {
	Path   string `json:"path"`
	Type   string `json:"type"` // "file", "dir" or "symlink"
	Mode   string `json:"mode"` // permission bits in octal
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Link   string `json:"link,omitempty"`
}

// sha256Of returns the hash of the file at path, "" when the manifest has no such file.
func (m manifest) sha256Of(path string) string {
	for _, e := range m.Entries {
		if e.Path == path && e.Type == "file" {
			return e.SHA256
		}
	}
	return ""
}

// backupDir is where this config directory keeps the backup of key.
func backupDir(key string) string { return config.Path("state", "originals", key) }

// backup is one backup directory and its manifest.
type backup struct {
	dir string
	m   manifest
}

func (b *backup) app() string { return filepath.Join(b.dir, "claude.app") }

// verify checks the copy in b against its manifest, file by file.
func (b *backup) verify() error {
	diffs, err := diffTree(b.app(), b.m.Entries)
	if err != nil {
		return fmt.Errorf("read backup %s: %w", b.dir, err)
	}
	if len(diffs) > 0 {
		return diffError("backup "+b.dir+" does not match its manifest", diffs)
	}
	return nil
}

// backupCandidates lists where a backup of t can be: the directory the record names, then
// this config directory's. The record's path counts only when it is absolute and ends in
// the key, so a record cannot point restore or removal at an unrelated directory.
func backupCandidates(t Target, rec Record) []string {
	var dirs []string
	if b := filepath.Clean(rec.Backup); rec.Backup != "" && filepath.IsAbs(b) && filepath.Base(b) == t.Key {
		dirs = append(dirs, b)
	}
	if d, err := filepath.Abs(backupDir(t.Key)); err == nil && (len(dirs) == 0 || dirs[0] != d) {
		dirs = append(dirs, d)
	}
	return dirs
}

// findBackup returns the first candidate whose manifest loads, without checking the copy.
func findBackup(t Target, rec Record) (*backup, error) {
	var first error
	for _, dir := range backupCandidates(t, rec) {
		m, err := loadManifestAt(dir, t.Key)
		if err == nil {
			return &backup{dir: dir, m: m}, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

// backups is what verifiedBackups found for a target.
type backups struct {
	ok      *backup // the first candidate that matches its manifest
	damaged *backup // the first candidate whose manifest loads but whose copy does not match
	damage  error   // what is wrong with damaged
}

// verifiedBackups checks every candidate in order, stopping at the first that matches its
// manifest. It reads every byte of the backups it checks, so a run calls it once.
func verifiedBackups(t Target, rec Record) backups {
	var bs backups
	for _, dir := range backupCandidates(t, rec) {
		m, err := loadManifestAt(dir, t.Key)
		if err != nil {
			continue
		}
		b := &backup{dir: dir, m: m}
		if err := b.verify(); err != nil {
			if bs.damaged == nil {
				bs.damaged, bs.damage = b, err
			}
			continue
		}
		bs.ok = b
		break
	}
	return bs
}

func hashFile(path string) (sum string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	size, err = io.Copy(h, f)
	if err != nil {
		return "", 0, fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

// scanTree lists every path under root (not root itself) in lexical order, so parents come
// before their children.
func scanTree(root string) ([]entry, error) {
	var out []entry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		e, err := describe(root, p)
		if err != nil {
			return err
		}
		out = append(out, e)
		return nil
	})
	return out, err
}

func describe(root, p string) (entry, error) {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return entry{}, err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return entry{}, err
	}
	e := entry{Path: filepath.ToSlash(rel), Mode: fmt.Sprintf("%04o", fi.Mode().Perm())}
	switch {
	case fi.Mode().IsRegular():
		e.Type = "file"
		e.SHA256, e.Size, err = hashFile(p)
	case fi.IsDir():
		e.Type = "dir"
	case fi.Mode()&fs.ModeSymlink != 0:
		// A symlink's own mode follows the umask it was made under and nothing reads it.
		e.Type, e.Mode = "symlink", ""
		e.Link, err = os.Readlink(p)
	default:
		err = fmt.Errorf("%s: unexpected file type %s", p, fi.Mode().Type())
	}
	return e, err
}

// diffTree compares the tree at root with want and returns one line per difference.
func diffTree(root string, want []entry) ([]string, error) {
	have, err := scanTree(root)
	if err != nil {
		return nil, err
	}
	got := make(map[string]entry, len(have))
	for _, e := range have {
		got[e.Path] = e
	}
	var diffs []string
	for _, w := range want {
		g, ok := got[w.Path]
		delete(got, w.Path)
		switch {
		case !ok:
			diffs = append(diffs, w.Path+": missing")
		case g.Type != w.Type:
			diffs = append(diffs, fmt.Sprintf("%s: is a %s, want a %s", w.Path, g.Type, w.Type))
		case g.SHA256 != w.SHA256 || g.Size != w.Size || g.Link != w.Link:
			diffs = append(diffs, w.Path+": content differs")
		case g.Mode != w.Mode:
			diffs = append(diffs, fmt.Sprintf("%s: mode %s, want %s", w.Path, g.Mode, w.Mode))
		}
	}
	for _, e := range have {
		if _, extra := got[e.Path]; extra {
			diffs = append(diffs, e.Path+": not in the manifest")
		}
	}
	return diffs, nil
}

func diffError(what string, diffs []string) error {
	const show = 5
	more := ""
	if len(diffs) > show {
		more = fmt.Sprintf(" (and %d more)", len(diffs)-show)
		diffs = diffs[:show]
	}
	return fmt.Errorf("%s: %s%s", what, strings.Join(diffs, "; "), more)
}

// createBackup clones app into state/originals/<key>/ and writes its manifest. It builds
// the copy under a temporary name and renames it at the end, so an interrupted run never
// leaves something that looks like a finished backup. The caller has established that no
// verified backup is there: one that does not match its manifest is replaced.
func createBackup(ctx context.Context, key, app string) (*backup, error) {
	dir, err := filepath.Abs(backupDir(key))
	if err != nil {
		return nil, err
	}
	partial := dir + ".partial"
	if err := errors.Join(os.RemoveAll(partial), os.RemoveAll(dir)); err != nil {
		return nil, fmt.Errorf("clear old backup: %w", err)
	}
	if err := os.MkdirAll(partial, 0o755); err != nil {
		return nil, err
	}
	m, err := fillBackup(ctx, key, app, partial)
	if err == nil {
		err = os.Rename(partial, dir)
	}
	if err != nil {
		os.RemoveAll(partial)
		return nil, err
	}
	return &backup{dir: dir, m: m}, nil
}

func fillBackup(ctx context.Context, key, app, partial string) (manifest, error) {
	entries, err := scanTree(app)
	if err != nil {
		return manifest{}, fmt.Errorf("read %s: %w", app, err)
	}
	m := manifest{V: 1, Key: key, App: app, TakenAt: now(), Entries: entries}
	copyApp := filepath.Join(partial, "claude.app")
	if err := cloneTree(ctx, app, copyApp); err != nil {
		return manifest{}, err
	}
	diffs, err := diffTree(copyApp, entries)
	if err != nil {
		return manifest{}, err
	}
	if len(diffs) > 0 {
		return manifest{}, diffError("the copy differs from "+app, diffs)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return manifest{}, err
	}
	if err := os.WriteFile(filepath.Join(partial, "manifest.json"), append(b, '\n'), 0o644); err != nil {
		return manifest{}, err
	}
	return m, nil
}

func loadManifestAt(dir, key string) (manifest, error) {
	var m manifest
	path := filepath.Join(dir, "manifest.json")
	b, err := readSmall(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("read %s: %w", path, err)
	}
	if m.Key != key || len(m.Entries) == 0 {
		return m, fmt.Errorf("read %s: not a manifest for %s", path, key)
	}
	return m, nil
}

// errVersionGone means the version directory a restore or a staging step was to write into no
// longer exists.
var errVersionGone = errors.New("the version directory is gone (Desktop removed this version)")

// restoreTree makes live byte-identical to the backup b, which the caller has verified:
// files that differ are cloned back under a temporary name and renamed into place, paths
// the manifest does not list are removed, and the result is checked against the manifest.
// It never recreates the version directory around live: Desktop may delete an old version
// at any moment, and a restore that brought it back would leave an untracked copy of a
// whole CLI. So it checks that directory first and makes missing directories with Mkdir,
// which fails rather than create a vanished parent.
func restoreTree(ctx context.Context, live string, b *backup) (restored, removed int, err error) {
	if _, err := os.Stat(filepath.Dir(live)); errors.Is(err, fs.ErrNotExist) {
		return 0, 0, fmt.Errorf("%s: %w; nothing to restore", filepath.Dir(live), errVersionGone)
	}
	if err := os.Mkdir(live, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return 0, 0, err
	}
	for _, e := range b.m.Entries {
		changed, err := restoreEntry(ctx, live, b.app(), e)
		if err != nil {
			return restored, removed, err
		}
		if changed {
			restored++
		}
	}
	if removed, err = removeExtras(live, b.m.Entries); err != nil {
		return restored, removed, err
	}
	diffs, err := diffTree(live, b.m.Entries)
	if err != nil {
		return restored, removed, err
	}
	if len(diffs) > 0 {
		return restored, removed, diffError(live+" still differs from the backup", diffs)
	}
	return restored, removed, nil
}

func restoreEntry(ctx context.Context, live, backup string, e entry) (changed bool, err error) {
	dst := filepath.Join(live, filepath.FromSlash(e.Path))
	src := filepath.Join(backup, filepath.FromSlash(e.Path))
	var perm os.FileMode
	if e.Type != "symlink" {
		mode, err := strconv.ParseUint(e.Mode, 8, 32)
		if err != nil {
			return false, fmt.Errorf("manifest entry %s: mode %q", e.Path, e.Mode)
		}
		perm = os.FileMode(mode)
	}
	cur, err := describe(live, dst)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if exists && cur.Type == e.Type && cur.SHA256 == e.SHA256 && cur.Size == e.Size && cur.Link == e.Link {
		if cur.Mode == e.Mode {
			return false, nil
		}
		return true, os.Chmod(dst, perm)
	}
	if exists && cur.Type != e.Type {
		if err := os.RemoveAll(dst); err != nil {
			return false, err
		}
	}
	switch e.Type {
	case "dir":
		if err := os.Mkdir(dst, perm); err != nil {
			return false, err
		}
		return true, os.Chmod(dst, perm)
	case "symlink":
		tmp := dst + ".restore" + stagedSuffix
		removeIfExists(tmp)
		if err := os.Symlink(e.Link, tmp); err != nil {
			return false, err
		}
		return true, os.Rename(tmp, dst)
	default:
		tmp := dst + ".restore" + stagedSuffix
		removeIfExists(tmp)
		if err := cloneFile(ctx, src, tmp); err != nil {
			return false, err
		}
		if err := os.Chmod(tmp, perm); err != nil {
			os.Remove(tmp)
			return false, err
		}
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			return false, err
		}
		return true, nil
	}
}

// removeExtras deletes every path under live that want does not list. A directory that is
// not listed goes with everything in it.
func removeExtras(live string, want []entry) (int, error) {
	listed := make(map[string]bool, len(want))
	for _, e := range want {
		listed[e.Path] = true
	}
	var extras []string
	err := filepath.WalkDir(live, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == live {
			return nil
		}
		rel, _ := filepath.Rel(live, p)
		if listed[filepath.ToSlash(rel)] {
			return nil
		}
		extras = append(extras, p)
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for i, p := range extras {
		if err := os.RemoveAll(p); err != nil {
			return i, err
		}
	}
	return len(extras), nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// pruneBackups deletes state/originals/<key>/ and <key>.partial/ when key names no
// version directory under Desktop's claude-code directory. It decides by key, never by
// the path a manifest recorded, so a moved home directory does not make a live version look
// gone. Any doubt keeps the backup: Desktop's directory missing or unreadable, or a backup
// that a target's record names.
func pruneBackups() []string {
	if !scanDesktop {
		return nil
	}
	ts, present, ok := scanDesktopRoot(desktopRoot())
	if !ok {
		return nil
	}
	named := map[string]bool{}
	for _, t := range ts {
		if rec, err := readRecord(t.recordPath()); err == nil && rec.Backup != "" {
			named[filepath.Clean(rec.Backup)] = true
		}
	}
	dir, err := filepath.Abs(config.Path("state", "originals"))
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		name := e.Name()
		key := strings.TrimSuffix(name, ".partial")
		p := filepath.Join(dir, name)
		if !e.IsDir() || !keyPart.MatchString(key) || present[key] || named[p] {
			continue
		}
		if os.RemoveAll(p) == nil {
			removed = append(removed, name)
		}
	}
	return removed
}
