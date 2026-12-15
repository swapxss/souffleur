package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
)

// The macOS layout: the real CLI re-signed as claude.real, the shim in its place, the
// bundle re-sealed. docs/design.md, "macOS layout".

func installDesktop(r *run, self string) (action, layout string, err error) {
	t := r.t
	f := t.inspect()
	switch f.state {
	case stateInstalled:
		if f.rec.Build == build.Version {
			r.printf("  %-12s build %s is already installed\n", "check", f.rec.Build)
			return actionNone, f.rec.Layout, nil
		}
		r.op = "upgrade"
		return actionUpgraded, f.rec.Layout, upgradeDesktop(r, self, f.rec, false)
	case stateBroken:
		return "", f.rec.Layout, r.seq(step{"check", func() (string, error) { return "", brokenError(t, f) }})
	}
	bs := verifiedBackups(t, f.rec)
	if f.state == stateAdopted && bs.ok == nil {
		// An earlier tool with the same layout. Its shim is replaced; its configuration is
		// not carried over. (With a verified backup, it is an install of ours that stopped
		// between staging claude.real and writing its record: freshDesktop recovers it.)
		r.op = "upgrade"
		r.printf("  warning: %s was installed by an earlier tool. souffleur reads its own configuration in\n"+
			"           %s, not that tool's: copy over what you still want (append.md, drop-servers,\n"+
			"           subagent-append.md).\n", t.Key, config.Dir())
		return actionUpgraded, LayoutResignAdopted, upgradeDesktop(r, self, Record{Layout: LayoutResignAdopted}, true)
	}
	return actionInstalled, LayoutResign, freshDesktop(r, self, f, bs)
}

// freshDesktop is steps 1 to 9, after recovering whatever an earlier run, Desktop or
// another tool left.
func freshDesktop(r *run, self string, f found, bs backups) error {
	t := r.t
	var sum, ent string
	var bk *backup // set once a verified backup is in place; rollback restores from it
	defer func() { removeIfExists(ent) }()

	// A verified backup of this key is Desktop's original. It is kept, and the bundle is put
	// back to it first, so the check below looks at Desktop's bytes and not at what another
	// tool re-signed.
	kept, damaged, damage := bs.ok, bs.damaged, bs.damage
	var steps []step
	if f.state != stateClean || kept != nil {
		steps = append(steps, step{"recover", func() (string, error) { return recoverDesktop(r, f, kept) }})
	}
	steps = append(steps,
		step{"check", func() (string, error) {
			if err := checkSelf(self); err != nil {
				return "", err
			}
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			d, err := checkOriginal(t, "Mach-O")
			if err != nil {
				return "", err
			}
			team, err := checkTeam(r.ctx, t)
			return left + d + team, err
		}},
		step{"backup", func() (string, error) {
			note := ""
			if kept != nil {
				bk = kept
				note = fmt.Sprintf("kept the verified backup in %s (%d paths)", bk.dir, len(bk.m.Entries))
			} else {
				if damaged != nil {
					note = fmt.Sprintf("replaced %s, which did not match its manifest (%v); ", damaged.dir, damage)
				}
				b, err := createBackup(r.ctx, t.Key, t.App)
				if err != nil {
					return "", err
				}
				bk = b
				note += fmt.Sprintf("cloned claude.app to %s; %d paths match the manifest", bk.dir, len(bk.m.Entries))
			}
			if sum = bk.m.sha256Of("Contents/MacOS/claude"); sum == "" {
				return "", fmt.Errorf("the manifest in %s has no Contents/MacOS/claude", bk.dir)
			}
			return note + "; claude has sha256 " + sum[:12], nil
		}},
		step{"entitlements", func() (string, error) {
			var n int
			var err error
			ent, n, err = extractEntitlements(r.ctx, t.Exe)
			return fmt.Sprintf("%d entitlements from claude", n), err
		}},
		step{"stage-real", func() (string, error) { return stageReal(r.ctx, t, ent) }},
		step{"stage-shim", func() (string, error) { return stageSignedShim(r.ctx, t, self, ent) }},
		step{"preflight", func() (string, error) { return preflight(r.ctx, t.stagedPath()) }},
		step{"swap", func() (string, error) { return swapBoth(t) }},
		step{"seal", func() (string, error) { return seal(r.ctx, t, ent) }},
		step{"record", func() (string, error) { return record(t, newRecord(LayoutResign, sum, bk.dir)) }},
	)
	err := r.seq(steps...)
	if err == nil || failedAt(err) == "recover" || failedAt(err) == "check" {
		return err
	}
	return r.rolledBack(err, r.rollbackFresh(bk))
}

// recoverDesktop puts the version directory back to a clean state before a fresh install:
// the stale record goes, and the bundle is restored from a verified backup when there is
// one; without one, claude is already the original-sized CLI and only claude.real goes.
func recoverDesktop(r *run, f found, kept *backup) (string, error) {
	t := r.t
	var notes []string
	switch {
	case f.state == stateAdopted:
		notes = append(notes, "an unfinished install was found (claude.real without a record)")
	case f.state == statePutBack && f.hasRec:
		notes = append(notes, "the original CLI is back under a stale record")
	case f.state == statePutBack:
		notes = append(notes, "claude.real is a leftover beside the original CLI")
	}
	if f.hasRec {
		if err := removeIfExists(t.recordPath()); err != nil {
			return "", err
		}
		notes = append(notes, "removed "+t.recordPath())
	}
	if kept != nil {
		restored, removed, err := restoreTree(r.ctx, t.App, kept)
		if err != nil {
			return "", err
		}
		if restored+removed == 0 {
			notes = append(notes, "the bundle matches the backup in "+kept.dir)
		} else {
			notes = append(notes, fmt.Sprintf("restored %d paths and removed %d from the backup in %s", restored, removed, kept.dir))
		}
	} else if f.real {
		if err := removeIfExists(t.realPath()); err != nil {
			return "", err
		}
		notes = append(notes, "removed the leftover claude.real")
	}
	return strings.Join(notes, "; "), nil
}

// checkTeam is the last part of step 1: Desktop's download is signed by its developer.
func checkTeam(ctx context.Context, t Target) (string, error) {
	if !requireTeamSignature {
		return "", nil
	}
	team, err := teamIdentifier(ctx, t.Exe)
	if err != nil {
		return "", err
	}
	if team == "" {
		return "", fmt.Errorf("%s is signed ad hoc, without a team identifier: it is not the copy Desktop downloaded "+
			"(another tool re-signed it), so it cannot be backed up as the original. A Desktop update brings a signed copy", t.Exe)
	}
	return ", team " + team, nil
}

// rollbackFresh undoes a fresh install: the bundle goes back to the backup and the backup
// is dropped. When the restore fails the backup stays, so uninstall can finish the job.
func (r *run) rollbackFresh(bk *backup) error {
	t := r.t
	return r.undo(
		step{"record", func() (string, error) {
			err := errors.Join(removeIfExists(t.recordPath()), removeIfExists(t.recordPath()+stagedSuffix))
			return "no record left", err
		}},
		step{"restore", func() (string, error) {
			left, err := removeStagedFiles(t)
			if err != nil || bk == nil {
				// Without a backup nothing has changed the bundle yet.
				return left + "nothing else to undo", err
			}
			restored, removed, err := restoreTree(r.ctx, t.App, bk)
			if errors.Is(err, errVersionGone) {
				return err.Error() + "; the backup is left for pruning", nil
			}
			if err != nil {
				return "", fmt.Errorf("%w; the backup stays in %s", err, bk.dir)
			}
			return fmt.Sprintf("%srestored %d paths and removed %d; the bundle matches the backup", left, restored, removed),
				dropBackup(bk.dir)
		}},
	)
}

// upgradeDesktop is steps 5 to 9, with the entitlements read back from claude.real. old is
// the record being replaced; adopting is true for an earlier tool's install.
func upgradeDesktop(r *run, self string, old Record, adopting bool) error {
	t := r.t
	var ent string
	swapped := false
	defer func() { removeIfExists(ent) }()
	backupPath := ""
	if b, _ := findBackup(t, old); b != nil && !adopting {
		backupPath = b.dir
	}

	err := r.seq(
		step{"check", func() (string, error) {
			if !isRegular(t.realPath()) {
				return "", fmt.Errorf("%s is missing although %s says the shim is installed; run souffleur uninstall", t.realPath(), t.recordPath())
			}
			if err := checkSelf(self); err != nil {
				return "", err
			}
			left, err := removeStagedFiles(t)
			if adopting {
				return left + "claude.real is there without a record (an earlier tool); adopting it", err
			}
			return left + "claude.real is there; replacing only the shim", err
		}},
		step{"entitlements", func() (string, error) {
			var n int
			var err error
			ent, n, err = extractEntitlements(r.ctx, t.realPath())
			return fmt.Sprintf("%d entitlements from claude.real", n), err
		}},
		step{"stage-shim", func() (string, error) { return stageSignedShim(r.ctx, t, self, ent) }},
		step{"preflight", func() (string, error) {
			// The staged shim needs the real CLI beside it. The link is removed with stageDir.
			if err := os.Link(t.realPath(), t.realStagedPath()); err != nil {
				return "", fmt.Errorf("link claude.real for the preflight: %w", err)
			}
			return preflight(r.ctx, t.stagedPath())
		}},
		step{"swap", func() (string, error) {
			d, err := swapShim(t)
			swapped = err == nil
			return d, err
		}},
		step{"seal", func() (string, error) { return seal(r.ctx, t, ent) }},
		step{"record", func() (string, error) {
			return record(t, newRecord(old.Layout, old.Original.SHA256, backupPath))
		}},
	)
	if err == nil || failedAt(err) == "check" {
		return err
	}
	if !swapped {
		return r.rolledBack(err, r.undo(step{"staged", func() (string, error) {
			left, rmErr := removeStagedFiles(t)
			if errors.Is(err, errVersionGone) {
				return left + "nothing to undo; the backup is left for pruning", rmErr
			}
			return left + "the installed shim stays", rmErr
		}}))
	}
	// The previous shim is gone once the new one is swapped in, so the known good state left
	// is the original CLI; the next Desktop session installs again.
	bs := verifiedBackups(t, old)
	steps, cleanup := r.originalSteps(old, bs)
	defer cleanup()
	steps = append(steps, step{"record", func() (string, error) {
		return "the original CLI is back", removeIfExists(t.recordPath())
	}})
	if bs.ok != nil {
		steps = append(steps, dropBackupStep(bs.ok.dir))
	}
	return r.rolledBack(err, r.undo(steps...))
}

// originalSteps are the steps that put Desktop's CLI back in place of the shim: restore
// from a verified backup (byte for byte), else move claude.real back and seal the bundle.
// A damaged backup falls back to the move-back when claude.real is there. When neither
// can work the single step fails and names the way out. cleanup removes the temporary
// entitlements file, whichever step the run stops at.
func (r *run) originalSteps(rec Record, bs backups) (steps []step, cleanup func()) {
	t := r.t
	var ent string
	cleanup = func() { removeIfExists(ent) }
	if b := bs.ok; b != nil {
		return []step{{"restore", func() (string, error) {
			// The stage directory is beside claude.app, so restoring the bundle leaves it: an
			// upgrade stopped after its preflight leaves a signed shim and a link to claude.real there.
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			restored, removed, err := restoreTree(r.ctx, t.App, b)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%srestored %d paths from %s and removed %d; the bundle matches the manifest",
				left, restored, b.dir, removed), nil
		}}}, cleanup
	}
	if bs.damaged != nil {
		if !isRegular(t.realPath()) && !looksOriginal(t.Exe) {
			return []step{{"restore", func() (string, error) {
				return "", fmt.Errorf("%w; claude.real is not there to move back either. Delete %s and reinstall "+
					"this version from Desktop", bs.damage, bs.damaged.dir)
			}}}, cleanup
		}
		r.printf("  warning: %v; moving claude.real back instead (delete %s to take a fresh backup next time)\n",
			bs.damage, bs.damaged.dir)
	} else if rec.Layout == LayoutResign {
		_, err := findBackup(t, rec)
		r.printf("  warning: no usable backup (%v); moving claude.real back instead\n", err)
	}
	return []step{
		{"restore", func() (string, error) {
			moved, err := moveRealBack(t)
			if err != nil {
				return "", err
			}
			if !moved {
				return "claude.real was already moved back", nil
			}
			return "moved claude.real back to claude", nil
		}},
		{"entitlements", func() (string, error) {
			var n int
			var err error
			ent, n, err = extractEntitlements(r.ctx, t.Exe)
			return fmt.Sprintf("%d entitlements from claude", n), err
		}},
		{"seal", func() (string, error) { return seal(r.ctx, t, ent) }},
	}, cleanup
}

func uninstallDesktop(r *run) (action, layout string, err error) {
	t := r.t
	f := t.inspect()
	if f.state == stateClean {
		left, err := removeStagedFiles(t)
		r.printf("  %-12s %snothing installed\n", "check", left)
		return actionNone, "", errors.Join(err, removeIfExists(healPath(t.Key)))
	}
	bs := verifiedBackups(t, f.rec)
	layout = f.rec.Layout
	if f.state != statePutBack && !f.recOK {
		// Without a record, a verified backup of ours says whose install this was.
		layout = LayoutResignAdopted
		if bs.ok != nil {
			layout = LayoutResign
		}
	}
	var steps []step
	var cleanup func()
	if f.state == statePutBack && bs.ok == nil {
		steps, cleanup = r.putBackSteps()
	} else {
		steps, cleanup = r.originalSteps(f.rec, bs)
	}
	defer cleanup()
	steps = append(steps, step{"record", func() (string, error) { return unrecord(t) }})
	// The backup goes after the check that the bundle matches it, and after the record, so
	// an interrupted uninstall can always start over from it.
	if bs.ok != nil {
		steps = append(steps, dropBackupStep(bs.ok.dir))
	}
	if err := r.seq(steps...); err != nil {
		return actionUninstalled, layout, err
	}
	if bs.ok == nil && f.state != statePutBack {
		r.printf("  note: the CLI is back, signed ad hoc with its original entitlements. It works the same\n" +
			"        but is not byte-identical to Desktop's download: there was no backup to restore from.\n")
	}
	return actionUninstalled, layout, nil
}

// putBackSteps uninstall a directory whose original-sized CLI is already back
// (statePutBack) when there is no verified backup: claude.real goes, and the bundle is
// sealed again only if it no longer verifies, so a bundle Desktop restored keeps its own
// signature.
func (r *run) putBackSteps() (steps []step, cleanup func()) {
	t := r.t
	var ent string
	return []step{
		{"restore", func() (string, error) {
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			if err := removeIfExists(t.realPath()); err != nil {
				return "", err
			}
			return left + "claude is the original-sized CLI already; removed claude.real if it was there", nil
		}},
		{"seal", func() (string, error) {
			if verifyBundle(r.ctx, t.App) == nil {
				return "claude.app verifies as it is; its signature is left alone", nil
			}
			var err error
			if ent, _, err = extractEntitlements(r.ctx, t.Exe); err != nil {
				return "", err
			}
			return seal(r.ctx, t, ent)
		}},
	}, func() { removeIfExists(ent) }
}

func dropBackup(dir string) error { return os.RemoveAll(dir) }

// dropBackupStep removes a backup once the bundle has been checked against it. Failing to
// remove it does not fail the run: the CLI is already back, and prune or the next install
// deals with the copy.
func dropBackupStep(dir string) step {
	return step{"backup", func() (string, error) {
		if err := dropBackup(dir); err != nil {
			return fmt.Sprintf("warning: could not remove %s: %v", dir, err), nil
		}
		return "removed " + dir, nil
	}}
}

// makeStageDir creates stageDir, and only that: MkdirAll would bring back a version directory
// Desktop removed meanwhile, and a rollback would then restore a whole claude.app into it.
// A missing version directory fails with errVersionGone.
func makeStageDir(t Target) error {
	err := os.Mkdir(t.stageDir(), 0o755)
	switch {
	case err == nil, errors.Is(err, fs.ErrExist):
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s: %w", t.Root, errVersionGone)
	}
	return err
}

// stageReal is step 4: clone claude into stageDir as claude.real and sign the clone.
func stageReal(ctx context.Context, t Target, ent string) (string, error) {
	staged := t.realStagedPath()
	if err := makeStageDir(t); err != nil {
		return "", err
	}
	if err := removeIfExists(staged); err != nil {
		return "", err
	}
	if err := cloneFile(ctx, t.Exe, staged); err != nil {
		return "", err
	}
	// Left alone, codesign makes the identifier from the file name, with a hash that changes with
	// every version.
	if err := sign(ctx, staged, ent, "-i", "claude"+realSuffix); err != nil {
		return "", err
	}
	return fmt.Sprintf("claude cloned to %s and signed ad hoc", t.inRoot(staged)), nil
}

// stageSignedShim is step 5.
func stageSignedShim(ctx context.Context, t Target, self, ent string) (string, error) {
	if err := makeStageDir(t); err != nil {
		return "", err
	}
	if err := stageShim(ctx, self, t.stagedPath()); err != nil {
		return "", err
	}
	if err := sign(ctx, t.stagedPath(), ent); err != nil {
		return "", err
	}
	return fmt.Sprintf("build %s copied to %s and signed", build.Version, t.inRoot(t.stagedPath())), nil
}

// swapBoth is step 7 of a fresh install, the first change to the bundle. claude.real goes first:
// a Desktop launch between the two renames still finds its own CLI at claude.
func swapBoth(t Target) (string, error) {
	if err := os.Rename(t.realStagedPath(), t.realPath()); err != nil {
		return "", err
	}
	d, err := swapShim(t)
	return "claude.real is in place; " + d, err
}

// swapShim puts the staged shim in claude's place and removes what is left of the staging.
func swapShim(t Target) (string, error) {
	d, err := swap(t)
	if err != nil {
		return "", err
	}
	// The shim is in place whether or not this works; the next check step removes what stays.
	_ = os.RemoveAll(t.stageDir())
	return d, nil
}

// swap renames the staged shim over the CLI. One that is already running keeps the inode it
// started from.
func swap(t Target) (string, error) {
	if err := os.Rename(t.stagedPath(), t.Exe); err != nil {
		return "", err
	}
	return t.inRoot(t.stagedPath()) + " is now " + filepath.Base(t.Exe), nil
}

// inRoot is path as seen from the target's directory, for messages.
func (t Target) inRoot(path string) string {
	if rel, err := filepath.Rel(t.Root, path); err == nil {
		return rel
	}
	return path
}

// seal is step 8.
func seal(ctx context.Context, t Target, ent string) (string, error) {
	if err := sign(ctx, t.App, ent); err != nil {
		return "", err
	}
	if err := verifyBundle(ctx, t.App); err != nil {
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

// unrecord removes the record and the hook's back-off state for this version directory,
// the last things an uninstall removes.
func unrecord(t Target) (string, error) {
	if err := errors.Join(removeIfExists(t.recordPath()), removeIfExists(healPath(t.Key))); err != nil {
		return "", err
	}
	return "removed " + t.recordPath(), nil
}

// moveRealBack renames claude.real over claude. With no claude.real it accepts "already
// moved back" only when claude is original-sized: a shim there would mean the CLI is gone.
func moveRealBack(t Target) (moved bool, err error) {
	if !isRegular(t.realPath()) {
		if !looksOriginal(t.Exe) {
			return false, fmt.Errorf("%s is missing and %s is not the CLI: the CLI file is gone. "+
				"Reinstall this version from Desktop", t.realPath(), t.Exe)
		}
		_, err := removeStagedFiles(t)
		return false, err
	}
	if err := os.Rename(t.realPath(), t.Exe); err != nil {
		return false, err
	}
	_, err = removeStagedFiles(t)
	return true, err
}

// removeStagedFiles removes stagedFiles. It returns a description for the step's line, empty
// when there was nothing.
func removeStagedFiles(t Target) (string, error) {
	var names []string
	for _, p := range stagedFiles(t) {
		if err := os.RemoveAll(p); err != nil {
			return "", err
		}
		names = append(names, filepath.Base(p))
	}
	if len(names) == 0 {
		return "", nil
	}
	return "removed leftover " + strings.Join(names, ", ") + "; ", nil
}

// stagedFiles lists what an interrupted run can leave: the stage directory and *.staged files
// anywhere in the bundle (or beside an SSH host's CLI), and a staged record. Install, uninstall
// and doctor all go by this list.
func stagedFiles(t Target) []string {
	var found []string
	if t.Kind == KindDesktop {
		filepath.WalkDir(t.App, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, stagedSuffix) {
				found = append(found, p)
			}
			return nil
		})
		if _, err := os.Lstat(t.stageDir()); err == nil {
			found = append(found, t.stageDir())
		}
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
	return found
}

func failedAt(err error) string {
	var se *StepError
	if errors.As(err, &se) {
		return se.Step
	}
	return ""
}
