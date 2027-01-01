//go:build darwin || linux

package agentgroup

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// Supported reports whether agents are recorded on this platform.
const Supported = true

const (
	killedWait = 2 * time.Second
	poll       = 10 * time.Millisecond
)

// GroupEnded reports whether every process of the group p leads has exited, by the
// rules of a chat host's agent. It fails when the group may be another program's.
func (p Process) GroupEnded() (bool, error) {
	// Nothing recorded, or its numbers are in use again.
	if p.PID <= 1 || persistenthost.BeforeThisBoot(p.Start) {
		return true, nil
	}
	group, err := members(p.PID)
	if err != nil || len(group) == 0 {
		return err == nil, err
	}
	leader := persistenthost.StartRecord(p.PID)
	switch {
	case p.Start == "":
		return false, errors.Errorf("processes %v run in process group %d, and the start of its leader was not recorded", group, p.PID)
	case leader == "":
		return false, errors.Errorf("processes %v run in process group %d, and its leader is gone", group, p.PID)
	}
	// A number that still names a group is not given out again, so with another
	// leader the recorded group is empty.
	return leader != p.Start, nil
}

// EndGroup ends the group p leads, and fails unless it is gone. A group that may
// be another program's gets grace to end by itself, and no signal.
func (p Process) EndGroup(ctx context.Context, grace time.Duration) error {
	ended, err := p.waitGroup(ctx, grace, func(_ bool, err error) bool { return err == nil })
	if ended || err != nil {
		return err
	}
	if err := persistenthost.LeaveAgentGroup(p.PID, p.Start); err != nil {
		return err
	}
	killErr := aoprocess.TerminateGroup(p.PID, grace)
	ended, err = p.waitGroup(ctx, killedWait, func(ended bool, _ error) bool { return ended })
	if ended {
		return nil
	}
	return errors.Join(killErr, err, errors.Errorf("process group %d still runs", p.PID))
}

func (p Process) waitGroup(ctx context.Context, wait time.Duration, done func(bool, error) bool) (bool, error) {
	for deadline := time.Now().Add(wait); ; time.Sleep(poll) {
		ended, err := p.GroupEnded()
		if done(ended, err) || ctx.Err() != nil || time.Now().After(deadline) {
			return ended, err
		}
	}
}
