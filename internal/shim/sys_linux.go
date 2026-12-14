package shim

import (
	"os"
	"os/signal"
	"syscall"
)

// dupStdin makes fd this process's stdin. dup3, because linux/arm64 has no dup2.
func dupStdin(fd int) error { return syscall.Dup3(fd, 0, 0) }

// parentDeathSignal is what the kernel sends the filter the moment the thread that started it
// is gone. The shim forks the filter and execs the CLI from one locked thread, so that thread
// is the CLI's for as long as the CLI lives. A catchable signal rather than SIGKILL, so the
// filter still writes its record on the way out.
const parentDeathSignal = syscall.SIGUSR2

func filterSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: parentDeathSignal}
}

// notifyParentDeath sends endParent when the parent-death signal arrives and the parent pid
// has really changed; the same signal sent by anyone else while the CLI lives is ignored.
func notifyParentDeath(pid int, end chan<- string) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, parentDeathSignal)
	go func() {
		for range c {
			if os.Getppid() != pid {
				end <- endParent
				return
			}
		}
	}()
}
