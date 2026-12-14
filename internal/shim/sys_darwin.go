package shim

import "syscall"

// dupStdin makes fd this process's stdin.
func dupStdin(fd int) error { return syscall.Dup2(fd, 0) }

// filterSysProcAttr is nil: macOS has no parent-death signal, so the filter's own poll of its
// parent pid is what ends it when the CLI goes.
func filterSysProcAttr() *syscall.SysProcAttr { return nil }

// notifyParentDeath does nothing on macOS; watchParent's poll covers it.
func notifyParentDeath(pid int, end chan<- string) {}
