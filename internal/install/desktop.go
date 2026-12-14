package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
)

// The macOS layout: the real CLI re-signed as claude.real, the shim in its place, the
// bundle re-sealed. docs/design.md, "macOS layout".

func installDesktop(r *run, self string) (action, layout string, err error) {
	t := r.t
	rec, ok, adopted := t.installed()
	switch {
	case ok && rec.Build == build.Version && isRegular(t.realPath()):
		r.printf("  %-12s build %s is already installed\n", "check", rec.Build)
		return actionNone, rec.Layout, nil
	case ok:
		r.op = "upgrade"
		return actionUpgraded, rec.Layout, upgradeDesktop(r, self, rec.Layout, rec.Original.SHA256)
	case adopted && hasBackup(t.Key):
		// An install of ours stopped between staging claude.real and writing its record (a
		// crash, or the hook's time limit). Undo it from its backup and start again.
		err := r.seq(step{"recover", func() (string, error) {
			d, err := restoreDesktop(t)
			return "an unfinished install was found; " + d, err
		}})
		if err != nil {
			return "", "", err
		}
	case adopted:
		r.op = "upgrade"
		return actionUpgraded, LayoutResignAdopted, upgradeDesktop(r, self, LayoutResignAdopted, "")
	}
	return actionInstalled, LayoutResign, freshDesktop(r, self)
}

// freshDesktop is steps 1 to 9.
func freshDesktop(r *run, self string) error {
	t := r.t
	var sum, ent string
	var m manifest
	backedUp := false
	defer func() { removeIfExists(ent) }()

	err := r.seq(
		step{"check", func() (string, error) {
			if err := checkSelf(self); err != nil {
				return "", err
			}
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			d, err := checkOriginal(t, "Mach-O")
			return left + d, err
		}},
		step{"backup", func() (string, error) {
			var err error
			if m, err = createBackup(t.Key, t.App); err != nil {
				return "", err
			}
			backedUp = true
			if sum = m.sha256Of("Contents/MacOS/claude"); sum == "" {
				return "", fmt.Errorf("the manifest has no Contents/MacOS/claude")
			}
			return fmt.Sprintf("cloned claude.app to %s; %d paths match the manifest; claude has sha256 %s",
				backupDir(t.Key), len(m.Entries), sum[:12]), nil
		}},
		step{"entitlements", func() (string, error) {
			var n int
			var err error
			ent, n, err = extractEntitlements(t.Exe)
			return fmt.Sprintf("%d entitlements from claude", n), err
		}},
		step{"stage-real", func() (string, error) { return stageReal(t, ent) }},
		step{"stage-shim", func() (string, error) { return stageSignedShim(t, self, ent) }},
		step{"preflight", func() (string, error) { return preflight(t.stagedPath()) }},
		step{"swap", func() (string, error) { return swap(t) }},
		step{"seal", func() (string, error) { return seal(t, ent) }},
		step{"record", func() (string, error) { return record(t, newRecord(LayoutResign, sum)) }},
	)
	if err == nil || failedAt(err) == "check" {
		return err
	}
	return r.rolledBack(err, r.rollbackFresh(backedUp, m))
}

// rollbackFresh undoes a fresh install: the bundle goes back to the backup and the backup
// is dropped. When the restore fails the backup stays, so uninstall can finish the job.
func (r *run) rollbackFresh(backedUp bool, m manifest) error {
	t := r.t
	recErr := errors.Join(removeIfExists(t.recordPath()), removeIfExists(t.recordPath()+stagedSuffix))
	if !backedUp {
		// Nothing after the backup ran, so the bundle is untouched.
		r.printf("  %-12s nothing to undo\n", "rollback")
		return recErr
	}
	restored, removed, err := restoreTree(t.App, backupApp(t.Key), m)
	if err != nil {
		return errors.Join(err, recErr, fmt.Errorf("the backup stays at %s", backupDir(t.Key)))
	}
	r.printf("  %-12s restored %d paths and removed %d; the bundle matches the backup\n", "rollback", restored, removed)
	return errors.Join(recErr, os.RemoveAll(backupDir(t.Key)))
}

// upgradeDesktop is steps 5 to 9, with the entitlements read back from claude.real.
func upgradeDesktop(r *run, self, layout, originalSHA string) error {
	t := r.t
	var ent string
	swapped := false
	defer func() { removeIfExists(ent) }()

	err := r.seq(
		step{"check", func() (string, error) {
			if !isRegular(t.realPath()) {
				return "", fmt.Errorf("%s is missing although %s says the shim is installed; run souffleur uninstall", t.realPath(), t.recordPath())
			}
			if err := checkSelf(self); err != nil {
				return "", err
			}
			left, err := removeStagedFiles(t)
			if _, recorded, _ := t.installed(); !recorded {
				return left + "claude.real is there without a record (an earlier tool); adopting it", err
			}
			return left + "claude.real is there; replacing only the shim", err
		}},
		step{"entitlements", func() (string, error) {
			var n int
			var err error
			ent, n, err = extractEntitlements(t.realPath())
			return fmt.Sprintf("%d entitlements from claude.real", n), err
		}},
		step{"stage-shim", func() (string, error) { return stageSignedShim(t, self, ent) }},
		step{"preflight", func() (string, error) { return preflight(t.stagedPath()) }},
		step{"swap", func() (string, error) {
			d, err := swap(t)
			swapped = err == nil
			return d, err
		}},
		step{"seal", func() (string, error) { return seal(t, ent) }},
		step{"record", func() (string, error) { return record(t, newRecord(layout, originalSHA)) }},
	)
	if err == nil || failedAt(err) == "check" {
		return err
	}
	if !swapped {
		_, rbErr := removeStagedFiles(t)
		if rbErr == nil {
			r.printf("  %-12s removed the staged shim; the installed one stays\n", "rollback")
		}
		return r.rolledBack(err, rbErr)
	}
	// The previous shim is gone once the new one is swapped in, so the known good state left
	// is the original CLI; the next Desktop session installs again.
	return r.rolledBack(err, r.rollbackToOriginal(layout))
}

func (r *run) rollbackToOriginal(layout string) error {
	t := r.t
	if layout == LayoutResign {
		if m, err := loadManifest(t.Key); err == nil {
			restored, removed, err := restoreTree(t.App, backupApp(t.Key), m)
			if err != nil {
				return err
			}
			r.printf("  %-12s restored %d paths from the backup and removed %d; the original CLI is back\n", "rollback", restored, removed)
			return errors.Join(removeIfExists(t.recordPath()), os.RemoveAll(backupDir(t.Key)))
		}
	}
	if err := moveBack(t); err != nil {
		return err
	}
	r.printf("  %-12s moved claude.real back to claude and re-sealed the bundle\n", "rollback")
	return removeIfExists(t.recordPath())
}

func uninstallDesktop(r *run) (action, layout string, err error) {
	t := r.t
	rec, ok, adopted := t.installed()
	if !ok && !adopted {
		left, err := removeStagedFiles(t)
		stale, sErr := dropStaleRecord(t)
		r.printf("  %-12s %s%snothing installed\n", "check", left, stale)
		return actionNone, "", errors.Join(err, sErr)
	}
	layout = rec.Layout
	if !ok {
		layout = LayoutResignAdopted
	}
	_, mErr := loadManifest(t.Key)
	if mErr == nil && (layout == LayoutResign || !ok) {
		err := r.seq(
			step{"restore", func() (string, error) { return restoreDesktop(t) }},
			step{"record", func() (string, error) { return unrecord(t) }},
		)
		if err == nil {
			r.dropBackup()
		}
		return actionUninstalled, layout, err
	}
	if layout == LayoutResign {
		r.printf("  warning: no usable backup (%v); moving claude.real back instead\n", mErr)
	}
	var ent string
	defer func() { removeIfExists(ent) }()
	err = r.seq(
		step{"entitlements", func() (string, error) {
			src := t.realPath()
			if !isRegular(src) {
				src = t.Exe // an earlier uninstall already moved it back
			}
			var n int
			var err error
			ent, n, err = extractEntitlements(src)
			return fmt.Sprintf("%d entitlements from %s", n, filepath.Base(src)), err
		}},
		step{"restore", func() (string, error) {
			moved, err := moveRealBack(t)
			if !moved {
				return "claude.real was already moved back", err
			}
			return "moved claude.real back to claude", err
		}},
		step{"seal", func() (string, error) { return seal(t, ent) }},
		step{"record", func() (string, error) { return unrecord(t) }},
	)
	if err == nil {
		r.printf("  note: the CLI is back, signed ad hoc with its original entitlements. It works the same\n" +
			"        but is not byte-identical to Desktop's download: there was no backup to restore from.\n")
	}
	return actionUninstalled, layout, err
}

func (r *run) dropBackup() {
	if err := os.RemoveAll(backupDir(r.t.Key)); err != nil {
		r.printf("  warning: could not remove the backup %s: %v\n", backupDir(r.t.Key), err)
	}
}

func hasBackup(key string) bool {
	_, err := loadManifest(key)
	return err == nil
}

func restoreDesktop(t Target) (string, error) {
	m, err := loadManifest(t.Key)
	if err != nil {
		return "", err
	}
	restored, removed, err := restoreTree(t.App, backupApp(t.Key), m)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("restored %d paths from the backup and removed %d; the bundle matches the manifest", restored, removed), nil
}

// stageReal is step 4: clone claude, sign the clone, rename it to claude.real.
func stageReal(t Target, ent string) (string, error) {
	staged := t.realStagedPath()
	if err := removeIfExists(staged); err != nil {
		return "", err
	}
	if err := cloneFile(t.Exe, staged); err != nil {
		return "", err
	}
	if err := sign(staged, ent); err != nil {
		return "", err
	}
	if err := os.Rename(staged, t.realPath()); err != nil {
		return "", err
	}
	return "claude cloned and signed ad hoc as claude.real", nil
}

// stageSignedShim is step 5.
func stageSignedShim(t Target, self, ent string) (string, error) {
	if err := stageShim(self, t.stagedPath()); err != nil {
		return "", err
	}
	if err := sign(t.stagedPath(), ent); err != nil {
		return "", err
	}
	return fmt.Sprintf("build %s copied to %s and signed", build.Version, filepath.Base(t.stagedPath())), nil
}

// swap is step 7. A CLI that is already running keeps the inode it started from.
func swap(t Target) (string, error) {
	if err := os.Rename(t.stagedPath(), t.Exe); err != nil {
		return "", err
	}
	return filepath.Base(t.stagedPath()) + " is now " + filepath.Base(t.Exe), nil
}

// seal is step 8.
func seal(t Target, ent string) (string, error) {
	if err := sign(t.App, ent); err != nil {
		return "", err
	}
	if err := verifyBundle(t.App); err != nil {
		return "", err
	}
	return "claude.app signed; codesign -v --deep --strict passes", nil
}

func record(t Target, rec Record) (string, error) {
	if err := writeRecord(t.recordPath(), rec); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s: build %s, layout %s", t.recordPath(), rec.Build, rec.Layout), nil
}

func unrecord(t Target) (string, error) {
	if err := removeIfExists(t.recordPath()); err != nil {
		return "", err
	}
	return "removed " + t.recordPath(), nil
}

// moveBack is the uninstall of an install without a backup: claude.real goes back to
// claude and the bundle is sealed again.
func moveBack(t Target) error {
	src := t.realPath()
	if !isRegular(src) {
		src = t.Exe
	}
	ent, _, err := extractEntitlements(src)
	if err != nil {
		return err
	}
	defer os.Remove(ent)
	if _, err := moveRealBack(t); err != nil {
		return err
	}
	_, err = seal(t, ent)
	return err
}

func moveRealBack(t Target) (moved bool, err error) {
	if !isRegular(t.realPath()) {
		_, err := removeStagedFiles(t)
		return false, err
	}
	if err := os.Rename(t.realPath(), t.Exe); err != nil {
		return false, err
	}
	_, err = removeStagedFiles(t)
	return true, err
}

// removeStagedFiles removes what an interrupted run can leave: *.staged files anywhere in
// the bundle (or beside an SSH host's CLI) and a staged record. It returns a description
// for the step's line, empty when there was nothing.
func removeStagedFiles(t Target) (string, error) {
	var found []string
	if t.Kind == KindDesktop {
		filepath.WalkDir(t.App, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, stagedSuffix) {
				found = append(found, p)
			}
			return nil
		})
	} else {
		for _, p := range []string{t.stagedPath(), t.realStagedPath(), t.stagedPath() + realSuffix} {
			if _, err := os.Lstat(p); err == nil {
				found = append(found, p)
			}
		}
	}
	if _, err := os.Lstat(t.recordPath() + stagedSuffix); err == nil {
		found = append(found, t.recordPath()+stagedSuffix)
	}
	var names []string
	for _, p := range found {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		names = append(names, filepath.Base(p))
	}
	if len(names) == 0 {
		return "", nil
	}
	return "removed leftover " + strings.Join(names, ", ") + "; ", nil
}

func failedAt(err error) string {
	var se *StepError
	if errors.As(err, &se) {
		return se.Step
	}
	return ""
}
