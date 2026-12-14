package install

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

// staleLockAge is how long a held lock may last before doctor calls it stuck. An install
// takes about a second; the hook that runs it is killed after ten.
var staleLockAge = time.Minute

func status(w Writer) int {
	fmt.Fprintf(w, "souffleur %s\n", build.Version)
	fmt.Fprintf(w, "config  %s (off: %s, consent: %s, uninstall: %s)\n", config.Dir(),
		yesNo(config.Off()), yesNo(config.Exists("consent")), yesNo(config.Exists("uninstall")))

	fmt.Fprintln(w, "\ntargets")
	targets := discover()
	if len(targets) == 0 {
		fmt.Fprintf(w, "  none found in %s\n", strings.Join(scannedRoots(), " or "))
	}
	for _, t := range targets {
		fmt.Fprintf(w, "  %s %s\n", t.Kind, t.Key)
		fmt.Fprintf(w, "    cli    %s\n", t.Exe)
		fmt.Fprintf(w, "    state  %s\n", describeInstall(t))
		if _, ok, _ := t.installed(); ok {
			fmt.Fprintf(w, "    record %s\n", t.recordPath())
		}
	}

	fmt.Fprintln(w, "\nnewest session reports")
	printSessions(w, 5)
	return 0
}

func describeInstall(t Target) string {
	rec, ok, adopted := t.installed()
	switch {
	case ok:
		return fmt.Sprintf("installed, layout %s, build %s (%s), since %s",
			rec.Layout, rec.Build, compareBuild(rec.Build), rec.InstalledAt)
	case adopted:
		return fmt.Sprintf("installed by an earlier tool (%s without a record); souffleur install adopts it",
			filepath.Base(t.realPath()))
	}
	return "not installed"
}

func compareBuild(b string) string {
	if b == build.Version {
		return "this binary's build"
	}
	return "this binary is " + build.Version
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// sessionReport is what the hook writes to state/sessions/<id>.json; only the fields
// status prints.
type sessionReport struct {
	At      string `json:"at"`
	Source  string `json:"source"`
	Surface string `json:"surface"`
	Key     string `json:"key"`
	Action  string `json:"action"`
	Step    string `json:"step"`
	Error   string `json:"error"`
	Marker  struct {
		Present bool   `json:"present"`
		Valid   bool   `json:"valid"`
		Build   string `json:"build"`
		Mode    string `json:"mode"`
		Why     string `json:"why"`
	} `json:"marker"`
}

func printSessions(w io.Writer, n int) {
	dir := config.Path("state", "sessions")
	entries, _ := os.ReadDir(dir)
	type file struct {
		name string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			files = append(files, file{e.Name(), fi.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.After(files[j].mod)
		}
		return files[i].name > files[j].name
	})
	if len(files) == 0 {
		fmt.Fprintf(w, "  none in %s\n", dir)
	}
	for _, f := range files[:min(n, len(files))] {
		id := strings.TrimSuffix(f.name, ".json")
		var rep sessionReport
		b, err := os.ReadFile(filepath.Join(dir, f.name))
		if err == nil {
			err = json.Unmarshal(b, &rep)
		}
		if err != nil {
			fmt.Fprintf(w, "  %s  unreadable: %v\n", id, err)
			continue
		}
		fmt.Fprintf(w, "  %s  %s  %s %s  %s  %s\n", orDash(rep.At), id, orDash(rep.Source), orDash(rep.Surface),
			orDash(rep.Key), orDash(rep.Action))
		fmt.Fprintf(w, "      marker: %s\n", describeMarker(rep))
		if rep.Step != "" || rep.Error != "" {
			fmt.Fprintf(w, "      failed at %s: %s\n", orDash(rep.Step), rep.Error)
		}
	}
}

func describeMarker(rep sessionReport) string {
	m := rep.Marker
	switch {
	case !m.Present:
		return "none (the session did not start through a shim)"
	case !m.Valid:
		return "inherited from another process, not this session's shim"
	}
	return fmt.Sprintf("%s/%s, build %s", m.Mode, m.Why, m.Build)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// doctorRun collects findings; any problem makes doctor exit non-zero.
type doctorRun struct {
	w        io.Writer
	problems int
}

func (d *doctorRun) ok(format string, args ...any) {
	fmt.Fprintf(d.w, "  ok       "+format+"\n", args...)
}

func (d *doctorRun) note(format string, args ...any) {
	fmt.Fprintf(d.w, "  note     "+format+"\n", args...)
}

func (d *doctorRun) problem(format string, args ...any) {
	d.problems++
	fmt.Fprintf(d.w, "  PROBLEM  "+format+"\n", args...)
}

func doctor(w Writer) int {
	d := &doctorRun{w: w}
	fmt.Fprintf(w, "souffleur %s, config %s\n", build.Version, config.Dir())

	fmt.Fprintln(w, "\nlocks")
	busy := d.checkLocks()

	targets := discover()
	known := map[string]bool{}
	for _, t := range targets {
		known[t.Key] = true
		fmt.Fprintf(w, "\n%s %s\n", t.Kind, t.Key)
		if busy[t.Key] {
			d.note("an install is running on it now; skipped")
			continue
		}
		d.checkTarget(t)
	}
	if len(targets) == 0 {
		fmt.Fprintf(w, "\nno targets found in %s\n", strings.Join(scannedRoots(), " or "))
	}

	fmt.Fprintln(w, "\nbackups")
	d.checkBackups(known, busy)

	if d.problems == 0 {
		fmt.Fprintln(w, "\nno problems found")
		return 0
	}
	fmt.Fprintf(w, "\n%d problem(s) found\n", d.problems)
	return 1
}

// checkLocks reports locks held for longer than an install takes, and returns the keys
// whose lock is held right now so the other checks leave them alone.
func (d *doctorRun) checkLocks() map[string]bool {
	busy := map[string]bool{}
	dir := config.Path("state", "locks")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".lock") {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".lock")
		held, pid, since := lockHolder(filepath.Join(dir, e.Name()))
		if !held {
			continue
		}
		busy[key] = true
		if !since.IsZero() && time.Since(since) > staleLockAge {
			d.problem("lock %s held by pid %d since %s; that process looks stuck", key, pid, since.Format(time.RFC3339))
		} else {
			d.note("lock %s held by pid %d: an install is running", key, pid)
		}
	}
	if len(busy) == 0 {
		d.ok("no lock is held")
	}
	return busy
}

func (d *doctorRun) checkTarget(t Target) {
	rec, ok, adopted := t.installed()
	switch {
	case ok:
		d.ok("installed: layout %s, build %s", rec.Layout, rec.Build)
		if rec.Build != build.Version {
			d.problem("installed build %s differs from this binary's %s; run souffleur install to upgrade", rec.Build, build.Version)
		}
		if !isRegular(t.realPath()) {
			d.problem("%s is missing although %s says installed; run souffleur uninstall", t.realPath(), t.recordPath())
		}
	case adopted:
		d.problem("installed by an earlier tool (no %s); run souffleur install to adopt it", filepath.Base(t.recordPath()))
	default:
		d.ok("not installed")
	}
	d.checkLeftovers(t)
	if t.Kind == KindDesktop {
		d.checkSignatures(t)
		if ok && rec.Layout == LayoutResign && !hasBackup(t.Key) {
			d.problem("no backup in %s: uninstall can only move claude.real back, not restore byte for byte", backupDir(t.Key))
		}
	}
	if t.Kind == KindSSH && ok && rec.Original.SHA256 != "" && isRegular(t.realPath()) {
		if sum, _, err := hashFile(t.realPath()); err != nil {
			d.problem("%v", err)
		} else if sum != rec.Original.SHA256 {
			d.problem("%s has sha256 %s, the record says the original had %s", t.realPath(), sum, rec.Original.SHA256)
		} else {
			d.ok("%s matches the original's sha256", filepath.Base(t.realPath()))
		}
	}
}

func (d *doctorRun) checkSignatures(t Target) {
	if err := verifyBundle(t.App); err != nil {
		d.problem("signature: %v", err)
	} else {
		d.ok("codesign -v --deep --strict claude.app passes")
	}
	if isRegular(t.realPath()) {
		if _, err := tool(codesignTool, "-v", t.realPath()); err != nil {
			d.problem("signature: %v", err)
		} else {
			d.ok("codesign -v claude.real passes")
		}
	}
}

func (d *doctorRun) checkLeftovers(t Target) {
	var left []string
	add := func(p string) {
		if _, err := os.Lstat(p); err == nil {
			left = append(left, p)
		}
	}
	if t.Kind == KindDesktop {
		filepath.WalkDir(t.App, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() && strings.HasSuffix(p, stagedSuffix) {
				left = append(left, p)
			}
			return nil
		})
	} else {
		add(t.stagedPath())
		add(t.realStagedPath())
		add(t.stagedPath() + realSuffix)
	}
	add(t.recordPath() + stagedSuffix)
	for _, p := range left {
		d.problem("leftover from an interrupted run: %s (souffleur install or uninstall removes it)", p)
	}
}

// checkBackups verifies every backup against its manifest: a damaged backup would make
// uninstall refuse to restore.
func (d *doctorRun) checkBackups(known, busy map[string]bool) {
	dir := config.Path("state", "originals")
	entries, _ := os.ReadDir(dir)
	if len(entries) == 0 {
		d.ok("no backups")
	}
	for _, e := range entries {
		name := e.Name()
		if key, partial := strings.CutSuffix(name, ".partial"); partial {
			if !busy[key] {
				d.problem("unfinished backup %s; the next install of %s replaces it", filepath.Join(dir, name), key)
			}
			continue
		}
		if busy[name] {
			continue
		}
		m, err := loadManifest(name)
		if err != nil {
			d.problem("backup %s: %v", name, err)
			continue
		}
		diffs, err := diffTree(backupApp(name), m.Entries)
		switch {
		case err != nil:
			d.problem("backup %s: %v", name, err)
		case len(diffs) > 0:
			d.problem("%v", diffError("backup "+name+" does not match its manifest", diffs))
		default:
			d.ok("backup %s matches its manifest (%d paths)", name, len(m.Entries))
		}
		if !known[name] {
			d.note("backup %s belongs to a version directory that is gone; %s can be deleted", name, filepath.Join(dir, name))
		}
	}
}
