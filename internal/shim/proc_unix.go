//go:build darwin || linux

package shim

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

func newFileMode() os.FileMode {
	mask := syscall.Umask(0) // read the umask: there is no call that only reads it
	syscall.Umask(mask)
	return os.FileMode(0o666 &^ mask)
}

// execReal replaces this process with the real CLI, argv[0] set to its path, in our own
// environment (which carries the marker by now). The CLI keeps this pid, so Desktop's signals
// reach it and its exit status is Desktop's to read, with nothing in between.
func (s *shim) execReal(argv []string) {
	err := syscall.Exec(s.real, realArgs(s.real, argv), os.Environ())
	s.logLine(fmt.Sprintf("exec %s failed (%s)", s.real, errnoText(err)))
	msg := err.Error() // perror spells strerror with a capital letter
	fmt.Fprintf(os.Stderr, "souffleur: exec %s: %s\n", s.real, strings.ToUpper(msg[:1])+msg[1:])
	os.Exit(127)
}
