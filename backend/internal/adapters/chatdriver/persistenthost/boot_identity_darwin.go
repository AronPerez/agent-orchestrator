//go:build darwin

package persistenthost

import (
	"fmt"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func currentBootIdentity() (string, error) {
	return darwinBootIdentity(unix.Sysctl)
}

func darwinBootIdentity(readSysctl func(string) (string, error)) (string, error) {
	id, err := readSysctl("kern.bootsessionuuid")
	if err != nil {
		return "", err
	}
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return "", errors.New("boot session UUID is empty")
	}
	return "darwin:" + id, nil
}

func providerTreeDiesWithHost() bool { return false }

// processStartTime is the kernel's start time of pid, or "" when it cannot be read.
func processStartTime(pid int) string {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(p.Proc.P_pid) != pid {
		return ""
	}
	return fmt.Sprintf("%d.%06d", p.Proc.P_starttime.Sec, p.Proc.P_starttime.Usec)
}
