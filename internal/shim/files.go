package shim

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

// keepOriginals is how many <sha12>.md and subagent-<sha12>.md files originals/ keeps.
const keepOriginals = 50

func (s *shim) path(elem ...string) string {
	return filepath.Join(append([]string{s.dir}, elem...)...)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// readText reads a config file as UTF-8 text through config.ReadFile, so a FIFO, a device or a
// huge file reads as missing instead of holding up the session; a leading BOM is dropped there.
// Not valid UTF-8 is not ok either, the way the Swift original's
// String(contentsOfFile:encoding: .utf8) refused it.
func (s *shim) readText(name string) (string, bool) {
	b, ok := config.ReadFile(s.path(name))
	if !ok || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

// saveOriginal keeps what Desktop sent: originals/<prefix><sha>.md once, and
// originals/<prefix>latest.md every time. prefix is "" for the main block, "subagent-" for the
// other. Seeing a text again refreshes its file's mtime, so the cap below drops what Desktop
// stopped sending, not what it has been sending all along.
func (s *shim) saveOriginal(text, sha, prefix string) {
	dir := s.path("originals")
	os.Mkdir(dir, 0o777) // not MkdirAll: a config directory removed mid-session stays removed
	one := filepath.Join(dir, prefix+sha+".md")
	if exists(one) {
		now := time.Now()
		os.Chtimes(one, now, now)
	} else {
		s.writeAtomic(one, text)
	}
	pruneOriginals(dir, keepOriginals)
	s.writeAtomic(filepath.Join(dir, prefix+"latest.md"), text)
}

// writeAtomic writes to a temp file next to path and renames it over path. An existing file
// keeps its permissions; a new one gets fileMode.
func (s *shim) writeAtomic(path, text string) {
	mode := s.fileMode
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return
	}
	_, werr := f.WriteString(text)
	merr := f.Chmod(mode)
	cerr := f.Close()
	if werr != nil || merr != nil || cerr != nil || os.Rename(f.Name(), path) != nil {
		os.Remove(f.Name())
	}
}

// pruneOriginals deletes all but the newest keep content files in dir, by mtime. latest.md,
// subagent-latest.md and anything else that is not named like a content file stay.
func pruneOriginals(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type file struct {
		name string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if !e.Type().IsRegular() || !isContentName(e.Name()) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			files = append(files, file{e.Name(), fi.ModTime()})
		}
	}
	if len(files) <= keep {
		return
	}
	slices.SortFunc(files, func(a, b file) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	for _, f := range files[keep:] {
		os.Remove(filepath.Join(dir, f.name))
	}
}

// isContentName matches <sha12>.md and subagent-<sha12>.md, lowercase hex.
func isContentName(name string) bool {
	name = strings.TrimPrefix(name, "subagent-")
	hex, ok := strings.CutSuffix(name, ".md")
	if !ok || len(hex) != 12 {
		return false
	}
	for _, c := range []byte(hex) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
