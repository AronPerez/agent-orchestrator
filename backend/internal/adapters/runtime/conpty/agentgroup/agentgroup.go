// Package agentgroup tells a terminal host and its agent from later programs with
// their process numbers, and ends an agent that outlived its host.
package agentgroup

import (
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Process is a recorded process. Start is its persistenthost.StartRecord. Without
// a PID none was recorded.
type Process struct {
	PID   int
	Start string
}

// Of records pid as it runs now.
func Of(pid int) Process { return Process{PID: pid, Start: persistenthost.StartRecord(pid)} }

// Ended reports whether the process has exited. It fails when another program may
// have its number: then signal nothing.
func (p Process) Ended() (bool, error) {
	if exited(p.PID) {
		return true, nil
	}
	now := persistenthost.StartRecord(p.PID)
	if now == "" && exited(p.PID) {
		return true, nil // It exited in between.
	}
	if p.Start == "" || now == "" {
		return false, errors.Errorf("cannot tell whether process %d is still the recorded one: its start cannot be read", p.PID)
	}
	return now != p.Start, nil
}
