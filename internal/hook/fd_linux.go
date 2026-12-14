package hook

import "syscall"

// Linux on arm64 has no dup2 system call; dup3 with no flags is the same thing.
func dup2(from, to int) error { return syscall.Dup3(from, to, 0) }
