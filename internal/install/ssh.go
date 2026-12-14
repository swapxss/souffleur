package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
)

// The Linux layout on a Desktop SSH host: the real CLI renamed to F.real, byte for byte,
// and the shim in its place. docs/design.md, "Linux layout".

func installSSH(r *run, self string) (action, layout string, err error) {
	t := r.t
	rec, ok, adopted := t.installed()
	switch {
	case ok && rec.Build == build.Version && isRegular(t.realPath()):
		r.printf("  %-12s build %s is already installed\n", "check", rec.Build)
		return actionNone, rec.Layout, nil
	case ok:
		r.op = "upgrade"
		return actionUpgraded, LayoutRename, upgradeSSH(r, self, rec.Original.SHA256)
	case adopted:
		// An earlier tool used the same layout, so F.real is the original byte for byte and
		// the install can be taken over as it is.
		r.op = "upgrade"
		return actionUpgraded, LayoutRename, upgradeSSH(r, self, "")
	}
	return actionInstalled, LayoutRename, freshSSH(r, self)
}

func freshSSH(r *run, self string) error {
	t := r.t
	var sum string
	realMade, swapped := false, false
	err := r.seq(
		step{"check", func() (string, error) {
			if err := checkSelf(self); err != nil {
				return "", err
			}
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			d, err := checkOriginal(t, "ELF", "Mach-O")
			return left + d, err
		}},
		step{"stage-real", func() (string, error) {
			var err error
			if sum, err = copyReal(t); err != nil {
				return "", err
			}
			realMade = true
			return fmt.Sprintf("copied to %s with its mode; both have sha256 %s", filepath.Base(t.realPath()), sum[:12]), nil
		}},
		step{"stage-shim", func() (string, error) { return stageUnsignedShim(t, self) }},
		step{"preflight", func() (string, error) { return preflightSSH(t) }},
		step{"swap", func() (string, error) {
			d, err := swap(t)
			swapped = err == nil
			return d, err
		}},
		step{"record", func() (string, error) { return record(t, newRecord(LayoutRename, sum)) }},
	)
	if err == nil || failedAt(err) == "check" {
		return err
	}
	var rbErr error
	switch {
	case swapped:
		rbErr = os.Rename(t.realPath(), t.Exe)
	case realMade:
		rbErr = removeIfExists(t.realPath())
	}
	return r.rolledBack(err, r.finishSSHRollback(rbErr))
}

func upgradeSSH(r *run, self, originalSHA string) error {
	t := r.t
	swapped := false
	err := r.seq(
		step{"check", func() (string, error) {
			if !isRegular(t.realPath()) {
				return "", fmt.Errorf("%s is missing although %s says the shim is installed; run souffleur uninstall", t.realPath(), t.recordPath())
			}
			if err := checkSelf(self); err != nil {
				return "", err
			}
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			if originalSHA == "" {
				if originalSHA, _, err = hashFile(t.realPath()); err != nil {
					return "", err
				}
				return left + filepath.Base(t.realPath()) + " is there without a record (an earlier tool); adopting it", nil
			}
			return left + filepath.Base(t.realPath()) + " is there; replacing only the shim", nil
		}},
		step{"stage-shim", func() (string, error) { return stageUnsignedShim(t, self) }},
		step{"preflight", func() (string, error) { return preflightSSH(t) }},
		step{"swap", func() (string, error) {
			d, err := swap(t)
			swapped = err == nil
			return d, err
		}},
		step{"record", func() (string, error) { return record(t, newRecord(LayoutRename, originalSHA)) }},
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
	// As on macOS: once swapped, the previous shim is gone and the original is the known
	// good state.
	return r.rolledBack(err, r.finishSSHRollback(os.Rename(t.realPath(), t.Exe)))
}

func (r *run) finishSSHRollback(err error) error {
	_, sErr := removeStagedFiles(r.t)
	err = errors.Join(err, sErr, removeIfExists(r.t.recordPath()))
	if err == nil {
		r.printf("  %-12s %s is the original again\n", "rollback", filepath.Base(r.t.Exe))
	}
	return err
}

func uninstallSSH(r *run) (action, layout string, err error) {
	t := r.t
	rec, ok, adopted := t.installed()
	if !ok && !adopted {
		left, err := removeStagedFiles(t)
		stale, sErr := dropStaleRecord(t)
		r.printf("  %-12s %s%snothing installed\n", "check", left, stale)
		return actionNone, "", errors.Join(err, sErr)
	}
	name, realName := filepath.Base(t.Exe), filepath.Base(t.realPath())
	err = r.seq(
		step{"restore", func() (string, error) {
			moved := isRegular(t.realPath())
			if moved {
				if err := os.Rename(t.realPath(), t.Exe); err != nil {
					return "", err
				}
			}
			left, err := removeStagedFiles(t)
			if !moved {
				return left + realName + " was already moved back", err
			}
			return left + "moved " + realName + " back to " + name, err
		}},
		step{"verify", func() (string, error) {
			if rec.Original.SHA256 == "" {
				return "no recorded hash to compare with (installed by an earlier tool)", nil
			}
			sum, _, err := hashFile(t.Exe)
			if err != nil {
				return "", err
			}
			if sum != rec.Original.SHA256 {
				return "", fmt.Errorf("%s has sha256 %s, the original had %s", t.Exe, sum, rec.Original.SHA256)
			}
			return "sha256 matches the original", nil
		}},
		step{"record", func() (string, error) { return unrecord(t) }},
	)
	return actionUninstalled, LayoutRename, err
}

// copyReal copies F to F.real through a staged name and checks the copy against the
// original's sha256, which it returns.
func copyReal(t Target) (string, error) {
	sum, _, err := hashFile(t.Exe)
	if err != nil {
		return "", err
	}
	staged := t.realStagedPath()
	if err := removeIfExists(staged); err != nil {
		return "", err
	}
	if err := cloneFile(t.Exe, staged); err != nil {
		return "", err
	}
	got, _, err := hashFile(staged)
	if err == nil && got != sum {
		err = fmt.Errorf("the copy %s has sha256 %s, the original %s", staged, got, sum)
	}
	if err == nil {
		err = os.Rename(staged, t.realPath())
	}
	if err != nil {
		os.Remove(staged)
		return "", err
	}
	return sum, nil
}

func stageUnsignedShim(t Target, self string) (string, error) {
	if err := stageShim(self, t.stagedPath()); err != nil {
		return "", err
	}
	return fmt.Sprintf("build %s copied to %s, mode 755", build.Version, filepath.Base(t.stagedPath())), nil
}

// preflightSSH runs the staged shim the way it will run once in place. A shim named F
// finds its real CLI as F.real; staged as F.staged it would look for F.staged.real, so a
// hard link by that name, removed afterwards, lets the preflight reach the real CLI.
func preflightSSH(t Target) (string, error) {
	link := t.stagedPath() + realSuffix
	if err := removeIfExists(link); err != nil {
		return "", err
	}
	if err := os.Link(t.realPath(), link); err != nil {
		return "", fmt.Errorf("link %s for the preflight: %w", link, err)
	}
	defer os.Remove(link)
	return preflight(t.stagedPath())
}
