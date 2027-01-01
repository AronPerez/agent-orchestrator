package agentgroup

import (
	"os"
	"strconv"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

func exited(pid int) bool { return !processalive.Alive(pid) }

// members lists the processes of group that have not exited.
func members(group int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, errors.Errorf("read process group %d: %w", group, err)
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if of, err := syscall.Getpgid(pid); err == nil && of == group && !exited(pid) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
