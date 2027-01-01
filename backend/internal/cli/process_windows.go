//go:build windows

package cli

import (
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// supervisedSignals are what an agent's supervisor outlives: Ctrl-C.
var supervisedSignals = []os.Signal{os.Interrupt}

// passHangup is never called: a console sends no hangup.
func passHangup(*os.Process) {}

func terminalGone(io.Reader) bool { return false }

// detachSysProcAttr starts the desktop app in a new process group so it does not
// receive the console's CTRL_C/CTRL_BREAK from the terminal that ran `ao start`.
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}
