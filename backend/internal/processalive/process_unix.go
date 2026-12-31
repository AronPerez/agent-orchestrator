//go:build !windows

// Package processalive probes whether an operating-system process id still
// maps to a live process.
package processalive

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"syscall"

	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// Alive reports whether pid maps to a running process. EPERM counts as alive:
// the process exists even if the current user cannot signal it. Zombies are
// treated as not alive because the executable has already exited; only its
// parent has not reaped the process table entry yet.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !isZombie(pid)
}

func isZombie(pid int) bool {
	// Linux has this in /proc, and small containers have no ps. The program name may
	// hold any character, so count from its closing parenthesis: the state comes first,
	// the thread count 17 fields later. The state is that of the main thread alone, so
	// the process is over only when no other thread is left.
	if stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		fields := bytes.Fields(stat[bytes.LastIndexByte(stat, ')')+1:])
		return len(fields) > 17 && string(fields[0]) == "Z" && string(fields[17]) == "1"
	}
	out, err := aoprocess.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	return bytes.HasPrefix(bytes.TrimSpace(out), []byte("Z"))
}

// Exited reports that pid is proven gone: signal 0 fails with ESRCH, as for
// Node's process.kill(pid, 0). Unlike Alive, a zombie or a process owned by
// another user still exists, so protocols that only take over a lock from an
// exited holder match tools that use that check.
func Exited(pid int) bool {
	if pid <= 0 {
		return false
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
