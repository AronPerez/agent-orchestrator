package acp

import (
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var _ ports.ChatAgentStartReporter = (*conversation)(nil)

// AgentStartedAt implements ports.ChatAgentStartReporter.
func (c *conversation) AgentStartedAt() time.Time {
	return c.proc.startedAt
}
