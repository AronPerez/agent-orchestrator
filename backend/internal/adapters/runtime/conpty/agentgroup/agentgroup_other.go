//go:build !darwin && !linux

package agentgroup

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// Supported reports whether agents are recorded on this platform.
const Supported = false

func exited(pid int) bool { return !processalive.Alive(pid) }

// GroupEnded always holds: no agent is recorded here.
func (Process) GroupEnded() (bool, error) { return true, nil }

// EndGroup has nothing to end here.
func (Process) EndGroup(context.Context, time.Duration) error { return nil }
