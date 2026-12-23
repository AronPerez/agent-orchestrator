//go:build linux

package persistenthost

import (
	"bytes"
	"os"
	"strconv"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func currentBootIdentity() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id") //nolint:gosec // Fixed kernel-provided boot identity path.
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("kernel boot identity is empty")
	}
	return "linux:" + id, nil
}

func providerTreeDiesWithHost() bool { return false }

// processStartTime is pid's start in clock ticks since boot, or "" when it cannot be read.
func processStartTime(pid int) string {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	// The command name is in parentheses and may contain ") "; field 22 is the 20th after it.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}
