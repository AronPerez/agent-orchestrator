//go:build !windows

package cli

import (
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// supervisedSignals are what an agent's supervisor outlives: Ctrl-C, hangup and terminate.
var supervisedSignals = []os.Signal{os.Interrupt, syscall.SIGHUP, syscall.SIGTERM}

// supervisorGrace is how long a supervisor told to end waits for its agent, which
// is longer than a stop takes to kill both.
const supervisorGrace = 5 * time.Second

// outlive keeps a supervisor told to end until its agent has ended. Its own end
// would hang up on the agent once more, in the middle of what that does on the
// first hangup. A stop tells both, a terminal that went away only the supervisor.
func outlive(sig os.Signal, child *os.Process, terminal io.Reader) {
	group, err := syscall.Getpgid(child.Pid)
	switch {
	case err != nil: // It has just ended.
	case group != syscall.Getpgrp():
		// It hears of it only if it had the terminal, which the kernel alone
		// knows and acts on when we end.
		endBy(sig)
	case sig == syscall.SIGHUP && terminalGone(terminal):
		// A stopped child hears of it only once it goes on, as the system has it.
		_ = child.Signal(syscall.SIGHUP)
		_ = child.Signal(syscall.SIGCONT)
	default:
		time.AfterFunc(supervisorGrace, func() {
			// Once its terminal is gone, only its group's leader tells whose it is.
			if !terminalGone(terminal) {
				endBy(sig)
			}
		})
	}
}

// endBy ends this process by sig, as if it were not caught.
func endBy(sig os.Signal) {
	signal.Reset(sig)
	if number, ok := sig.(syscall.Signal); ok { // Every signal here is one.
		_ = syscall.Kill(os.Getpid(), number)
	}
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
