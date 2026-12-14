//go:build darwin || linux

package shim

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func newFileMode() os.FileMode {
	mask := syscall.Umask(0) // read the umask: there is no call that only reads it
	syscall.Umask(mask)
	return os.FileMode(0o666 &^ mask)
}

// execReal replaces this process with the real CLI, argv[0] set to its path, in our own
// environment (which carries the marker by now).
func (s *shim) execReal(argv []string) {
	err := syscall.Exec(s.real, realArgs(s.real, argv), os.Environ())
	s.logLine(fmt.Sprintf("exec %s failed (%s)", s.real, errnoText(err)))
	msg := err.Error() // perror spells strerror with a capital letter
	fmt.Fprintf(os.Stderr, "souffleur: exec %s: %s\n", s.real, strings.ToUpper(msg[:1])+msg[1:])
	os.Exit(127)
}

// forwardSignals passes these on to the child; whether to quit is the child's call.
func forwardSignals(p *os.Process) {
	c := make(chan os.Signal, 16)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT,
		syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGWINCH)
	go func() {
		for s := range c {
			p.Signal(s)
		}
	}()
}

// exitLike ends this process the way the child ended: same exit code, or killed by the same signal.
func (s *shim) exitLike(st *os.ProcessState, err error) {
	if err != nil { // waitpid failed: the Swift original read the untouched status 0
		s.logLine("exit 0")
		s.finish(new(0), 0)
		os.Exit(0)
	}
	ws := st.Sys().(syscall.WaitStatus)
	if !ws.Signaled() {
		code := ws.ExitStatus()
		s.logLine(fmt.Sprintf("exit %d", code))
		s.finish(&code, 0)
		os.Exit(code)
	}
	sig := ws.Signal()
	s.logLine(fmt.Sprintf("killed by signal %d", int(sig)))
	s.finish(nil, int(sig))
	// The Go runtime keeps its own handler on most signals (SIGUSR1 would be ignored, SIGQUIT would
	// dump goroutines), so put the kernel's default back before raising it on ourselves.
	setSigDefault(sig)
	syscall.Kill(syscall.Getpid(), sig)
	// macOS may hand a process-directed signal to another thread and return first; exiting right
	// away won that race 7 times in 8 for SIGSEGV. Give it time to land. The exit code below is
	// only reached when the signal's default action is to ignore it, or it is blocked.
	time.Sleep(time.Second)
	os.Exit(128 + int(sig))
}
