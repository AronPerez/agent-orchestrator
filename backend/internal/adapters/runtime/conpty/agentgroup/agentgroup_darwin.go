package agentgroup

import (
	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// sZomb is SZOMB from <sys/proc.h>: the process exited and awaits reaping.
const sZomb = 5

// exited is processalive.Alive without starting ps, which every stop would wait for.
func exited(pid int) bool {
	if processalive.Exited(pid) {
		return true
	}
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && p.Proc.P_stat == sZomb
}

// members lists the processes of group that have not exited.
func members(group int) ([]int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", group)
	if err != nil {
		return nil, errors.Errorf("read process group %d: %w", group, err)
	}
	var pids []int
	for _, p := range procs {
		if p.Proc.P_stat != sZomb {
			pids = append(pids, int(p.Proc.P_pid))
		}
	}
	return pids, nil
}
