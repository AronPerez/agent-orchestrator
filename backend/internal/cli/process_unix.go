//go:build !windows

package cli

import (
	"os"
	"os/signal"
	"syscall"
)

// supervisedSignals are what an agent's supervisor outlives: Ctrl-C and hangup.
var supervisedSignals = []os.Signal{os.Interrupt, syscall.SIGHUP}

// passHangup tells child that its terminal is gone. A child in a process group of
// its own hears of it only if it had the terminal, which the kernel alone knows
// and acts on when we end: then the hangup ends us, as it would uncaught.
func passHangup(child *os.Process) {
	group, err := syscall.Getpgid(child.Pid)
	if err != nil {
		return // It has just ended.
	}
	if group == syscall.Getpgrp() {
		_ = child.Signal(syscall.SIGHUP)
		return
	}
	signal.Reset(syscall.SIGHUP)
	_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
}

// detachSysProcAttr puts the desktop app in a new session (Setsid) so it is no
// longer in the launcher's foreground process group and won't receive the
// terminal's SIGINT/SIGHUP.
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
