//go:build !windows

package cli

import (
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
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

// terminalGone reports whether in is a terminal whose other end has closed.
func terminalGone(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	// macOS reports the hangup only to those who ask for it.
	fds := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLHUP}} //nolint:gosec // A descriptor is a small number.
	_, err = unix.Poll(fds, 0)
	return err == nil && fds[0].Revents&unix.POLLHUP != 0
}

// detachSysProcAttr puts the desktop app in a new session (Setsid) so it is no
// longer in the launcher's foreground process group and won't receive the
// terminal's SIGINT/SIGHUP.
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
