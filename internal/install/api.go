// Package install puts the shim into a Desktop CLI and takes it out again.
// docs/design.md, "Install, upgrade, uninstall", is the contract.
//
// The exported names in this file are what the hook and the manager use; keep their
// signatures. Implementation lives in the other files of this package.
package install

import (
	"errors"
	"fmt"
	"time"
)

// Deadline, when set, cuts every lock wait and external tool to the time left before it.
// The hook sets it so an install rolls back before Claude Code's hook timeout kills it.
var Deadline time.Time

// Op selects what Main does.
type Op int

const (
	OpInstall Op = iota
	OpUninstall
)

// Kinds of target.
const (
	KindDesktop = "desktop" // macOS: .../claude-code/<version>/<hash>/claude.app/Contents/MacOS/claude
	KindSSH     = "ssh"     // Linux: $HOME/.claude/remote/ccd-cli/<name>
)

// Layouts recorded in .souffleur.json.
const (
	LayoutResign        = "resign"         // macOS, backed up byte for byte
	LayoutResignAdopted = "resign-adopted" // macOS, found installed by an earlier tool, no byte backup
	LayoutRename        = "rename"         // Linux SSH host
)

// Target is one place a CLI lives.
type Target struct {
	Kind string
	Key  string // "<version>-<hash>" for desktop, the file name for ssh
	Root string // desktop: .../claude-code/<version>/<hash>; ssh: the directory holding the file
	App  string // desktop: <Root>/claude.app; ssh: ""
	Exe  string // the path Desktop starts: .../MacOS/claude, or the ssh file
}

// Record is .souffleur.json.
type Record struct {
	V           int    `json:"v"`
	Build       string `json:"build"`
	Layout      string `json:"layout"`
	InstalledAt string `json:"installedAt"`
	Original    struct {
		SHA256 string `json:"sha256"`
	} `json:"original"`
	Backup string `json:"backup,omitempty"` // absolute path of state/originals/<key>, whatever config dir wrote it
}

// StepError says where an install, upgrade or uninstall stopped.
type StepError struct {
	Step string
	Err  error
}

func (e *StepError) Error() string { return fmt.Sprintf("%s: %v", e.Step, e.Err) }
func (e *StepError) Unwrap() error { return e.Err }

// ErrBusy means another process holds this target's lock for longer than the wait.
var ErrBusy = errors.New("another install holds the lock")

// TargetForCLI maps the executable path of a running CLI (claude, claude.real, F or F.real)
// to its target. ok is false for anything that is not a Desktop or SSH-host CLI: a Desktop CLI
// sits under Desktop's own claude-code directory (in the home directory, compared with
// symlinks resolved), whatever else has the same shape. A CLI running from Desktop's
// claude-code-fixed maps to the version directory it is a copy of; when that directory is gone,
// ok is true and the target has only its Kind (no Key): a Desktop CLI with nothing to install into.
func TargetForCLI(exe string) (t Target, ok bool) { return targetForCLI(exe) }

// Discover lists every target on this machine: Desktop version directories on macOS,
// files in $HOME/.claude/remote/ccd-cli on Linux.
func Discover() []Target { return discover() }

// Installed reports what is installed in t. ok means installed as docs/design.md defines
// it: .souffleur.json, claude.real (F.real), and a claude (F) that is not original-sized;
// rec is then the record. adopted is true when claude.real and a shim-sized claude are
// there without a record (an earlier tool). A record or claude.real beside an
// original-sized claude is neither: the original was put back, and Install recovers it. A
// shim-sized claude without claude.real is neither too, record or not: it is broken, Install
// refuses it and Uninstall restores it from the backup.
func (t Target) Installed() (rec Record, ok bool, adopted bool) { return t.installed() }

// Install installs into t, or upgrades the shim when another build is installed.
// self is the path of this binary. action is "installed", "upgraded" or "none".
// Every step is written to out; a failure rolls back and returns a *StepError or ErrBusy.
func Install(t Target, self string, out Writer) (action string, err error) {
	return install(t, self, nil, out)
}

// InstallIfUnchanged is Install for a caller that decided from what it read in t before
// taking the lock, as the hook does. seen is the build it found installed (rec.Build from
// Installed), "" when Installed did not report ok. Once it holds the lock it reads t again;
// when t holds another build by then, or one where there was none, or none where there was
// one, another run changed it in the meantime: nothing is done, the action is "none" and out
// says why. Without this, a session of an older build that waited for the lock would put its
// shim back over the newer one just installed.
func InstallIfUnchanged(t Target, self, seen string, out Writer) (action string, err error) {
	return install(t, self, &seen, out)
}

// Uninstall restores t. A failure returns a *StepError or ErrBusy.
func Uninstall(t Target, out Writer) error { return uninstall(t, out) }

// PruneBackups deletes the backups of version directories Desktop has removed, and
// returns their keys. A backup holds a clone of a CLI of about 300 MB; once Desktop
// deletes the original, the clone alone owns those blocks, so without this every Desktop
// update would leave one behind for good.
func PruneBackups() []string { return pruneBackups() }

// Main runs the install and uninstall commands; args are what follows the command.
func Main(op Op, args []string, stdout, stderr Writer) int { return mainCmd(op, args, stdout, stderr) }

// Status prints what is installed where and the newest session reports.
func Status(w Writer) int { return status(w) }

// Doctor checks signatures, hashes, staged leftovers and locks; non-zero when it finds a problem.
func Doctor(w Writer) int { return doctor(w) }
