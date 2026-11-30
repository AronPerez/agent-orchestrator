//go:build !windows

package tmux

import "syscall"

// signalProcessGroup sends sig ("-TERM" or "-KILL", pkill spelling) to the
// process group led by pid. tmux setsids each pane, so the pane pid is also its
// pgid. It reports whether the group existed to be signaled.
func signalProcessGroup(pid int, sig string) bool {
	if pid <= 1 {
		return false
	}
	s := syscall.SIGTERM
	if sig == "-KILL" {
		s = syscall.SIGKILL
	}
	err := syscall.Kill(-pid, s)
	return err == nil || err == syscall.EPERM
}

// processGroupAlive reports whether any process remains in the group led by
// pid. A signal-0 probe returns nil or EPERM for a live group and ESRCH once
// every member has exited.
func processGroupAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || err == syscall.EPERM
}
