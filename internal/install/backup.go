package install

import (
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

	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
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

func backupDir(key string) string    { return config.Path("state", "originals", key) }
func backupApp(key string) string    { return filepath.Join(backupDir(key), "claude.app") }
func manifestPath(key string) string { return filepath.Join(backupDir(key), "manifest.json") }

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
// leaves something that looks like a finished backup.
func createBackup(key, app string) (manifest, error) {
	dir := backupDir(key)
	partial := dir + ".partial"
	if err := errors.Join(os.RemoveAll(partial), os.RemoveAll(dir)); err != nil {
		return manifest{}, fmt.Errorf("clear old backup: %w", err)
	}
	if err := os.MkdirAll(partial, 0o755); err != nil {
		return manifest{}, err
	}
	m, err := fillBackup(key, app, partial)
	if err == nil {
		err = os.Rename(partial, dir)
	}
	if err != nil {
		os.RemoveAll(partial)
		return manifest{}, err
	}
	return m, nil
}

func fillBackup(key, app, partial string) (manifest, error) {
	entries, err := scanTree(app)
	if err != nil {
		return manifest{}, fmt.Errorf("read %s: %w", app, err)
	}
	m := manifest{V: 1, Key: key, App: app, TakenAt: now(), Entries: entries}
	copyApp := filepath.Join(partial, "claude.app")
	if err := cloneTree(app, copyApp); err != nil {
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

func loadManifest(key string) (manifest, error) {
	var m manifest
	b, err := os.ReadFile(manifestPath(key))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("read %s: %w", manifestPath(key), err)
	}
	if m.Key != key || len(m.Entries) == 0 {
		return m, fmt.Errorf("read %s: not a manifest for %s", manifestPath(key), key)
	}
	return m, nil
}

// restoreTree makes live byte-identical to the backup described by m: files that differ
// are cloned back under a temporary name and renamed into place, paths the manifest does
// not list are removed, and the result is checked against the manifest. It changes
// nothing until it has checked the backup itself.
func restoreTree(live, backup string, m manifest) (restored, removed int, err error) {
	diffs, err := diffTree(backup, m.Entries)
	if err != nil {
		return 0, 0, fmt.Errorf("read backup %s: %w", backup, err)
	}
	if len(diffs) > 0 {
		return 0, 0, diffError("backup "+backup+" does not match its manifest", diffs)
	}
	for _, e := range m.Entries {
		changed, err := restoreEntry(live, backup, e)
		if err != nil {
			return restored, removed, err
		}
		if changed {
			restored++
		}
	}
	if removed, err = removeExtras(live, m.Entries); err != nil {
		return restored, removed, err
	}
	diffs, err = diffTree(live, m.Entries)
	if err != nil {
		return restored, removed, err
	}
	if len(diffs) > 0 {
		return restored, removed, diffError(live+" still differs from the backup", diffs)
	}
	return restored, removed, nil
}

func restoreEntry(live, backup string, e entry) (changed bool, err error) {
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
		if err := os.MkdirAll(dst, perm); err != nil {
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
		if err := cloneFile(src, tmp); err != nil {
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

func pruneBackups() []string {
	dir := config.Path("state", "originals")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		key := e.Name()
		if !e.IsDir() || strings.HasSuffix(key, ".partial") {
			continue
		}
		m, err := loadManifest(key)
		if err != nil || m.App == "" {
			continue // unreadable or not a bundle backup: doctor reports it, nothing is guessed here
		}
		// Only a version directory that is positively gone counts; any other error (a
		// permission problem, a volume not mounted) leaves the backup alone.
		if _, err := os.Stat(filepath.Dir(m.App)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if os.RemoveAll(filepath.Join(dir, key)) == nil {
			removed = append(removed, key)
		}
	}
	return removed
}
