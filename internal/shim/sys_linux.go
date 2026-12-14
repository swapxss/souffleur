package shim

import "syscall"

// dupStdin makes fd this process's stdin. dup3, because linux/arm64 has no dup2.
func dupStdin(fd int) error { return syscall.Dup3(fd, 0, 0) }

// filterSysProcAttr has the kernel kill the filter the moment the thread that started it is
// gone. The shim forks the filter and execs the CLI from one locked thread, so that thread is
// the CLI's for as long as the CLI lives.
func filterSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
