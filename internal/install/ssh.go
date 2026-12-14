package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

// The Linux layout on a Desktop SSH host: the real CLI renamed to F.real, byte for byte,
// and the shim in its place. docs/design.md, "Linux layout".

func installSSH(r *run, self string) (action, layout string, err error) {
	t := r.t
	f := t.inspect()
	switch f.state {
	case stateInstalled:
		if f.rec.Build == build.Version {
			r.printf("  %-12s build %s is already installed\n", "check", f.rec.Build)
			return actionNone, f.rec.Layout, nil
		}
		r.op = "upgrade"
		return actionUpgraded, LayoutRename, upgradeSSH(r, self, f.rec.Original.SHA256)
	case stateAdopted:
		// An earlier tool used the same layout, so F.real is the original byte for byte and
		// the install can be taken over as it is. Its configuration is not.
		r.op = "upgrade"
		r.printf("  warning: %s was installed by an earlier tool. souffleur reads its own configuration in\n"+
			"           %s, not that tool's: copy over what you still want (append.md, drop-servers,\n"+
			"           subagent-append.md).\n", t.Key, config.Dir())
		return actionUpgraded, LayoutRename, upgradeSSH(r, self, "")
	case stateBroken:
		return "", LayoutRename, r.seq(step{"check", func() (string, error) { return "", brokenError(t, f) }})
	}
	return actionInstalled, LayoutRename, freshSSH(r, self, f)
}

func freshSSH(r *run, self string, f found) error {
	t := r.t
	var sum string
	realMade, swapped := false, false
	var steps []step
	if f.state == statePutBack {
		// F is an original-sized CLI again (Desktop uploaded it anew), so F.real and the
		// record are leftovers of an install that is no longer in effect.
		steps = append(steps, step{"recover", func() (string, error) {
			var gone []string
			for _, p := range []string{t.recordPath(), t.realPath()} {
				if _, err := os.Lstat(p); err == nil {
					if err := os.Remove(p); err != nil {
						return "", err
					}
					gone = append(gone, filepath.Base(p))
				}
			}
			return fmt.Sprintf("%s is an original-sized CLI again; removed the leftover %s",
				filepath.Base(t.Exe), strings.Join(gone, " and ")), nil
		}})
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
			d, err := checkOriginal(t, "ELF", "Mach-O")
			return left + d, err
		}},
		step{"stage-real", func() (string, error) {
			var err error
			if sum, err = copyReal(r.ctx, t); err != nil {
				return "", err
			}
			realMade = true
			return fmt.Sprintf("copied to %s with its mode; both have sha256 %s", filepath.Base(t.realPath()), sum[:12]), nil
		}},
		step{"stage-shim", func() (string, error) { return stageUnsignedShim(r.ctx, t, self) }},
		step{"preflight", func() (string, error) { return preflightSSH(r.ctx, t) }},
		step{"swap", func() (string, error) {
			d, err := swap(t)
			swapped = err == nil
			return d, err
		}},
		step{"record", func() (string, error) { return record(t, newRecord(LayoutRename, sum, "")) }},
	)
	err := r.seq(steps...)
	if err == nil || failedAt(err) == "recover" || failedAt(err) == "check" {
		return err
	}
	return r.rolledBack(err, r.undo(step{"restore", func() (string, error) {
		var err error
		switch {
		case swapped:
			err = os.Rename(t.realPath(), t.Exe)
		case realMade:
			err = removeIfExists(t.realPath())
		}
		return finishSSHRollback(t, err)
	}}))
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
		step{"stage-shim", func() (string, error) { return stageUnsignedShim(r.ctx, t, self) }},
		step{"preflight", func() (string, error) { return preflightSSH(r.ctx, t) }},
		step{"swap", func() (string, error) {
			d, err := swap(t)
			swapped = err == nil
			return d, err
		}},
		step{"record", func() (string, error) { return record(t, newRecord(LayoutRename, originalSHA, "")) }},
	)
	if err == nil || failedAt(err) == "check" {
		return err
	}
	if !swapped {
		return r.rolledBack(err, r.undo(step{"staged", func() (string, error) {
			left, err := removeStagedFiles(t)
			return left + "the installed shim stays", err
		}}))
	}
	// As on macOS: once swapped, the previous shim is gone and the original is the known
	// good state.
	return r.rolledBack(err, r.undo(step{"restore", func() (string, error) {
		return finishSSHRollback(t, os.Rename(t.realPath(), t.Exe))
	}}))
}

func finishSSHRollback(t Target, err error) (string, error) {
	_, sErr := removeStagedFiles(t)
	if err = errors.Join(err, sErr, removeIfExists(t.recordPath())); err != nil {
		return "", err
	}
	return filepath.Base(t.Exe) + " is the original again", nil
}

func uninstallSSH(r *run) (action, layout string, err error) {
	t := r.t
	f := t.inspect()
	if f.state == stateClean {
		left, err := removeStagedFiles(t)
		r.printf("  %-12s %snothing installed\n", "check", left)
		return actionNone, "", errors.Join(err, removeIfExists(healPath(t.Key)))
	}
	name, realName := filepath.Base(t.Exe), filepath.Base(t.realPath())
	rec := f.rec
	var steps []step
	if f.state == statePutBack {
		steps = append(steps, step{"restore", func() (string, error) {
			left, err := removeStagedFiles(t)
			if err != nil {
				return "", err
			}
			return left + name + " is an original-sized CLI already; removed " + realName + " if it was there",
				removeIfExists(t.realPath())
		}})
	} else {
		steps = append(steps,
			step{"restore", func() (string, error) {
				moved := isRegular(t.realPath())
				if !moved && !looksOriginal(t.Exe) {
					return "", fmt.Errorf("%s is missing and %s is not the CLI: the CLI file is gone. Delete %s; "+
						"Desktop uploads it again on its next connection", t.realPath(), t.Exe, t.Exe)
				}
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
		)
	}
	steps = append(steps, step{"record", func() (string, error) { return unrecord(t) }})
	return actionUninstalled, LayoutRename, r.seq(steps...)
}

// copyReal copies F to F.real through a staged name and checks the copy against the
// original's sha256, which it returns.
func copyReal(ctx context.Context, t Target) (string, error) {
	sum, _, err := hashFile(t.Exe)
	if err != nil {
		return "", err
	}
	staged := t.realStagedPath()
	if err := removeIfExists(staged); err != nil {
		return "", err
	}
	if err := cloneFile(ctx, t.Exe, staged); err != nil {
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

func stageUnsignedShim(ctx context.Context, t Target, self string) (string, error) {
	if err := stageShim(ctx, self, t.stagedPath()); err != nil {
		return "", err
	}
	return fmt.Sprintf("build %s copied to %s, mode 755", build.Version, filepath.Base(t.stagedPath())), nil
}

// preflightSSH runs the staged shim the way it will run once in place. A shim named F
// finds its real CLI as F.real; staged as F.staged it would look for F.staged.real, so a
// hard link by that name, removed afterwards, lets the preflight reach the real CLI.
func preflightSSH(ctx context.Context, t Target) (string, error) {
	link := t.stagedPath() + realSuffix
	if err := removeIfExists(link); err != nil {
		return "", err
	}
	if err := os.Link(t.realPath(), link); err != nil {
		return "", fmt.Errorf("link %s for the preflight: %w", link, err)
	}
	defer os.Remove(link)
	return preflight(ctx, t.stagedPath())
}
