//go:build !windows

package persistenthost

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

func configureProviderProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func startProviderProcess(cmd *exec.Cmd) (func(), error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {}, nil
}

// killProviderProcess asks the provider's process group to exit before it
// kills it, so the agent can stop the commands it runs in groups of their own.
func killProviderProcess(_ context.Context, cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return aoprocess.TerminateGroup(cmd.Process.Pid, 2*time.Second)
}

// endProviderGroup ends a killed host's agent group and reports whether it is proven gone.
func endProviderGroup(pid int, record string) bool {
	if gone, leads := providerGroupGone(pid, record); gone || !leads {
		return gone
	}
	if err := aoprocess.TerminateGroup(pid, 2*time.Second); err != nil {
		return false
	}
	for deadline := time.Now().Add(2 * time.Second); !providerGroupEmpty(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// providerGroupGone reports, signalling nothing, whether the recorded agent group is proven gone, and
// if not, whether its leader still runs.
func providerGroupGone(pid int, record string) (gone, leads bool) {
	boot, start, ok := strings.Cut(record, " ")
	current, err := currentBootIdentity()
	if !ok || err != nil {
		return false, false
	}
	if priorBootIdentity(boot, current) {
		return true, false // The reboot ended the group, and its numbers are in use again.
	}
	// kill(-1) would signal every process of the user.
	if pid <= 1 {
		return false, false
	}
	if providerGroupEmpty(pid) {
		return true, false
	}
	leader := processStartTime(pid)
	// Another start: a pid naming a group is never reused, so ours is empty. No leader: unprovable.
	return leader != "" && leader != start, leader == start
}

// ownProcessGroup is this service's process group.
var ownProcessGroup = syscall.Getpgrp

// leaveProcessGroup moves this service alone into a group of its own.
var leaveProcessGroup = func() error { return syscall.Setpgid(0, 0) }

// killProviderGroup ends at once every process of the agent's group.
func killProviderGroup(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

func providerGroupEmpty(pgid int) bool { return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) }

// terminateProviderProcess asks the hosted process group to exit.
func terminateProviderProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// openHostFile opens a chat host file for reading. Unlinking an open file is
// always allowed here, so a reader never blocks the host's cleanup.
func openHostFile(path string) (*os.File, error) {
	return os.Open(path) //nolint:gosec // AO-owned path derived from validated session id.
}

// hostFileBusy is a Windows sharing conflict, which Unix does not have.
func hostFileBusy(error) bool { return false }
