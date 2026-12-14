package shim

import (
	"syscall"
	"unsafe"
)

// setSigDefault sets sig to SIG_DFL with rt_sigaction. The kernel's struct sigaction is
// {handler, flags, restorer, mask} on amd64 and arm64; all zero means SIG_DFL, no flags, empty mask.
func setSigDefault(sig syscall.Signal) {
	var act [4]uint64
	syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&act)), 0, 8, 0, 0)
}
