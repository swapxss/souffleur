// Package proc reads just enough of the process table to find the Claude Code CLI that
// started the hook. docs/design.md, "The hook", step 5, is the contract.
package proc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Proc is one process: its id, its parent's id and the path it was started as. On Linux
// Exe is the executable (the /proc exe link); on macOS it is argv[0], which for the
// processes the hook cares about is the absolute path of the executable.
type Proc struct {
	Pid, PPid int
	Exe       string
}

// Table answers lookups by pid. The hook walks a handful of ancestors, so a table only
// has to answer for the pids it is asked about.
type Table interface {
	Get(pid int) (Proc, error)
}

// ErrNotFound means the process does not exist (any more) or cannot be read.
var ErrNotFound = errors.New("no such process")

// Map is a fixed table. Tests build their process chains with it.
type Map map[int]Proc

// Get implements Table.
func (m Map) Get(pid int) (Proc, error) {
	if p, ok := m[pid]; ok {
		return p, nil
	}
	return Proc{}, fmt.Errorf("pid %d: %w", pid, ErrNotFound)
}

// System is this machine's table. Each lookup is answered lazily and cached: reading the
// whole table up front costs more than the hook's time budget on a busy Mac (one
// `ps -axo` over ~1000 processes takes ~55 ms; one `ps -p` takes ~3 ms). Not safe for
// concurrent use; the hook walks from one goroutine.
func System() Table { return &cached{seen: map[int]Proc{}} }

type cached struct{ seen map[int]Proc }

func (c *cached) Get(pid int) (Proc, error) {
	if p, ok := c.seen[pid]; ok {
		return p, nil
	}
	p, err := c.lookup(pid)
	if err != nil {
		return Proc{}, err
	}
	c.seen[pid] = p
	return p, nil
}

// lookup answers for this process without asking the system: the walk always starts
// here and the kernel already told us our parent.
func (c *cached) lookup(pid int) (Proc, error) {
	if pid == os.Getpid() {
		exe, _ := os.Executable()
		return Proc{Pid: pid, PPid: os.Getppid(), Exe: exe}, nil
	}
	return lookup(pid)
}

// maxDepth bounds the walk so a corrupt or cyclic table cannot keep the hook busy.
const maxDepth = 64

// FindCLI walks up from startPid's parent, skipping shells, and returns the first
// process that is not a shell. It does not look further: a terminal claude started
// inside a Desktop session has the Desktop CLI as a grandparent, and that one is not
// the CLI running this hook.
func FindCLI(t Table, startPid int) (Proc, error) {
	p, err := t.Get(startPid)
	if err != nil {
		return Proc{}, err
	}
	for range maxDepth {
		if p.PPid <= 0 || p.PPid == p.Pid {
			return Proc{}, fmt.Errorf("reached pid %d (%s) without finding a process that is not a shell", p.Pid, p.Exe)
		}
		parent, err := t.Get(p.PPid)
		if err != nil {
			return Proc{}, err
		}
		if !isShell(parent.Exe) {
			return parent, nil
		}
		p = parent
	}
	return Proc{}, fmt.Errorf("more than %d shells above pid %d", maxDepth, startPid)
}

// shells are skipped by base name. busybox is here because on small Linux images /bin/sh
// is busybox, and /proc/<pid>/exe names the binary, not the sh link.
var shells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true, "env": true,
	"busybox": true,
}

// isShell reports whether exe is a shell. ps shows login shells as "-zsh".
func isShell(exe string) bool {
	return shells[strings.TrimPrefix(filepath.Base(exe), "-")]
}
