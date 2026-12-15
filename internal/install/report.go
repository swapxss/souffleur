package install

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
)

// staleLockAge is how long a held lock may last before doctor calls it stuck. An install
// takes a few seconds; the hook that runs it is killed after thirty.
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
		f := t.inspect()
		fmt.Fprintf(w, "    state  %s\n", describeInstall(t, f))
		if f.hasRec {
			fmt.Fprintf(w, "    record %s\n", t.recordPath())
		}
	}

	fmt.Fprintln(w, "\nnewest session reports")
	printSessions(w, 5)
	return 0
}

func describeInstall(t Target, f found) string {
	switch f.state {
	case stateInstalled:
		return fmt.Sprintf("installed, layout %s, build %s (%s), since %s",
			f.rec.Layout, f.rec.Build, compareBuild(f.rec.Build), f.rec.InstalledAt)
	case stateAdopted:
		return fmt.Sprintf("installed by an earlier tool (%s without a record); souffleur install adopts it",
			filepath.Base(t.realPath()))
	case statePutBack:
		return "not in effect: " + putBackWhat(t, f) + "; souffleur install recovers it"
	case stateBroken:
		return "broken: " + brokenError(t, f).Error()
	}
	return "not installed"
}

// putBackWhat describes a statePutBack target.
func putBackWhat(t Target, f found) string {
	if f.hasRec {
		return fmt.Sprintf("the original CLI is back at %s under %s", filepath.Base(t.Exe), filepath.Base(t.recordPath()))
	}
	return fmt.Sprintf("%s is a leftover beside the original CLI", filepath.Base(t.realPath()))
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

// sessionReport is what the hook writes to state/sessions/<id>.json (internal/hook's
// Report); only the fields status prints.
type sessionReport struct {
	At      string `json:"at"`
	Build   string `json:"build"`
	Source  string `json:"source"`
	Surface string `json:"surface"`
	Key     string `json:"key"`
	Action  string `json:"action"`
	Step    string `json:"step"`
	Error   string `json:"error"`
	Marker  struct {
		Present bool   `json:"present"`
		State   string `json:"state"` // empty in a report from before marker states
		Valid   bool   `json:"valid"`
		V       int    `json:"v"`
		Schema  int    `json:"schema"`
		Build   string `json:"build"`
		Mode    string `json:"mode"`
		Why     string `json:"why"`
		SameDir *bool  `json:"sameDir"` // absent when the marker had no dir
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
		b, err := readSmall(filepath.Join(dir, f.name))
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
		for _, l := range describeOutcome(rep) {
			fmt.Fprintf(w, "      %s\n", strings.ReplaceAll(l, "\n", "\n        "))
		}
	}
}

// describeOutcome is what a report's step and error say, worded by its action: "failed at"
// only for a failure; the step a provisional report was about to run; any other error as a
// note, prefixed with its step when there is one.
func describeOutcome(rep sessionReport) []string {
	var lines []string
	switch rep.Action {
	case "failed":
		return []string{fmt.Sprintf("failed at %s: %s", orDash(rep.Step), orDash(rep.Error))}
	case "installing":
		lines = append(lines, fmt.Sprintf("the hook was stopped mid-%s; the next Desktop session tries again", stepOr(rep.Step, "install")))
		if rep.Error != "" {
			lines = append(lines, "note: "+rep.Error)
		}
		return lines
	}
	if rep.Error != "" {
		prefix := ""
		if rep.Step != "" {
			prefix = rep.Step + ": "
		}
		lines = append(lines, "note: "+prefix+rep.Error)
	}
	return lines
}

// describeMarker words the marker state the hook classified (docs/design.md, "The marker") the
// way /souffleur status does. A report from before marker states has only present and valid.
func describeMarker(rep sessionReport) string {
	m := rep.Marker
	state := m.State
	if state == "" {
		switch {
		case !m.Present:
			state = "none"
		case m.Valid:
			state = "ours"
		default:
			state = "inherited"
		}
	}
	switch state {
	case "none":
		return "none (the session did not start through a shim)"
	case "inherited":
		return "inherited from another process, not this session's shim"
	case "unknown-protocol":
		v := "a marker protocol this build does not know"
		if m.V != 0 {
			v = fmt.Sprintf("marker protocol v=%d", m.V)
		}
		return "a newer shim with " + v + " runs this session; left alone, update the plugin"
	case "newer-schema":
		schema := ""
		if m.Schema != 0 {
			schema = fmt.Sprintf(" (%d)", m.Schema)
		}
		return "a newer shim that understands a newer config schema" + schema + " runs this session; left alone, update the plugin"
	case "ours":
		s := fmt.Sprintf("%s/%s, build %s", orDash(m.Mode), orDash(m.Why), orDash(m.Build))
		if m.Build != "" && rep.Build != "" && m.Build != rep.Build {
			s += "; the plugin is at " + rep.Build
		}
		if m.Why == "not-stream" || m.Why == "args-env-unparsed" {
			s += "; Desktop started this CLI in a way the shim does not recognise, so Desktop's text went through unchanged: look for a souffleur update"
		}
		if m.SameDir != nil && !*m.SameDir {
			s += "; it reads another config directory than the hook (SOUFFLEUR_DIR reaches the shim only from the environment Desktop starts with)"
		}
		return s
	}
	return "state " + state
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

	targets := discover()
	fmt.Fprintln(w, "\nlocks")
	busy := d.checkLocks(targets)

	present := map[string]bool{}
	for _, t := range targets {
		present[t.Key] = true
	}
	if scanDesktop {
		_, keys, _ := scanDesktopRoot(desktopRoot())
		for k := range keys {
			present[k] = true
		}
	}
	for _, t := range targets {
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
	d.checkBackups(present, busy)

	if d.problems == 0 {
		fmt.Fprintln(w, "\nno problems found")
		return 0
	}
	fmt.Fprintf(w, "\n%d problem(s) found\n", d.problems)
	return 1
}

// checkLocks reports locks held for longer than an install takes, and returns the keys
// whose lock is held right now so the other checks leave them alone.
func (d *doctorRun) checkLocks(targets []Target) map[string]bool {
	busy := map[string]bool{}
	for _, t := range targets {
		p := lockPath(t)
		held, exists, pid, since := lockHolder(p)
		switch {
		case held && !since.IsZero() && time.Since(since) > staleLockAge:
			busy[t.Key] = true
			d.problem("lock %s held by pid %d since %s; that process looks stuck", p, pid, since.Format(time.RFC3339))
		case held:
			busy[t.Key] = true
			d.note("lock %s held by pid %d: an install is running", p, pid)
		case exists:
			// A holder removes the file as it unlocks; one left behind was killed, and the next
			// run on this target takes it over and removes it.
			d.note("lock %s was left by a run that was stopped; the next install or uninstall removes it", p)
		}
	}
	if len(busy) == 0 {
		d.ok("no lock is held")
	}
	return busy
}

func (d *doctorRun) checkTarget(t Target) {
	f := t.inspect()
	switch f.state {
	case stateInstalled:
		d.ok("installed: layout %s, build %s", f.rec.Layout, f.rec.Build)
		if f.rec.Build != build.Version {
			d.problem("installed build %s differs from this binary's %s; run souffleur install to upgrade", f.rec.Build, build.Version)
		}
	case stateAdopted:
		d.problem("installed by an earlier tool (no %s); run souffleur install to adopt it", filepath.Base(t.recordPath()))
	case statePutBack:
		d.problem("the shim is not in effect: %s; souffleur install recovers it, souffleur uninstall cleans up", putBackWhat(t, f))
	case stateBroken:
		d.problem("%v", brokenError(t, f))
	default:
		d.ok("not installed")
	}
	d.checkLeftovers(t)
	if t.Kind == KindDesktop {
		d.checkSignatures(t)
		if f.state == stateInstalled && f.rec.Layout == LayoutResign {
			if b, err := findBackup(t, f.rec); b == nil {
				d.problem("no backup in %s (%v): uninstall can only move claude.real back, not restore byte for byte",
					backupDir(t.Key), err)
			} else if f.rec.Backup != "" && filepath.Clean(f.rec.Backup) != b.dir {
				d.note("the record names the backup %s, which is gone; using %s", f.rec.Backup, b.dir)
			}
		}
	}
	if t.Kind == KindSSH && f.state == stateInstalled && f.rec.Original.SHA256 != "" {
		if sum, _, err := hashFile(t.realPath()); err != nil {
			d.problem("%v", err)
		} else if sum != f.rec.Original.SHA256 {
			d.problem("%s has sha256 %s, the record says the original had %s", t.realPath(), sum, f.rec.Original.SHA256)
		} else {
			d.ok("%s matches the original's sha256", filepath.Base(t.realPath()))
		}
	}
}

func (d *doctorRun) checkSignatures(t Target) {
	ctx := context.Background()
	if err := verifyBundle(ctx, t.App); err != nil {
		d.problem("signature: %v", err)
	} else {
		d.ok("codesign -v --deep --strict claude.app passes")
	}
	if isRegular(t.realPath()) {
		if _, err := tool(ctx, codesignTool, "-v", t.realPath()); err != nil {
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
		add(t.stageDir())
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

// checkBackups verifies every backup in this config directory against its manifest. A
// damaged one is not used: uninstall moves claude.real back instead, and the next install
// replaces it.
func (d *doctorRun) checkBackups(present, busy map[string]bool) {
	dir := config.Path("state", "originals")
	entries, _ := os.ReadDir(dir)
	if len(entries) == 0 {
		d.ok("no backups")
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		if key, partial := strings.CutSuffix(name, ".partial"); partial {
			switch {
			case busy[key]:
			case present[key]:
				d.problem("unfinished backup %s; the next install of %s replaces it", path, key)
			default:
				d.problem("unfinished backup %s of a version directory that is gone; the next Desktop session's "+
					"housekeeping deletes it, or delete it yourself", path)
			}
			continue
		}
		if busy[name] {
			continue
		}
		m, err := loadManifestAt(path, name)
		if err != nil {
			d.problem("backup %s: %v; delete %s if nothing needs it", name, err, path)
			continue
		}
		b := &backup{dir: path, m: m}
		if err := b.verify(); err != nil {
			d.problem("%v; uninstall moves claude.real back instead of using it. Delete %s to let the next "+
				"install take a fresh backup", err, path)
		} else {
			d.ok("backup %s matches its manifest (%d paths)", name, len(m.Entries))
		}
		if !present[name] {
			d.note("backup %s belongs to a version directory that is gone; the next Desktop session's housekeeping "+
				"deletes it, or delete %s yourself", name, path)
		}
	}
}

// stepOr is step, or def when the report names none (the hook always does; a hand-made report may not).
func stepOr(step, def string) string {
	if step == "" {
		return def
	}
	return step
}
