package shim

import (
	"syscall"
	"unsafe"
)

// setSigDefault sets sig to SIG_DFL with the sigaction system call (Go's syscall.RawSyscall on
// darwin traps directly). The kernel's struct __sigaction is {handler, tramp, mask uint32,
// flags int32}; all zero means SIG_DFL, no flags, empty mask. The trampoline is stored per signal
// and unused for SIG_DFL.
func setSigDefault(sig syscall.Signal) {
	var act [3]uint64
	syscall.RawSyscall(syscall.SYS_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&act)), 0)
}
