//go:build !windows

package proctree

import "syscall"

// Freeze stops a process with SIGSTOP. A stopped process cannot spawn
// anything, and SIGKILL still ends it.
var Freeze = func(pid int) error { return syscall.Kill(pid, syscall.SIGSTOP) }

// Resume lets a frozen process run again.
func Resume(pid int) error { return syscall.Kill(pid, syscall.SIGCONT) }
