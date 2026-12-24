package codexappserver

import "github.com/aoagents/agent-orchestrator/backend/internal/ports"

var _ ports.ChatLiveTurnReporter = (*conversation)(nil)

// LiveTurnActive reports a turn of this thread that the host saw running when AO
// reattached and that has not ended since. A subagent's turn does not count: the
// thread takes messages while its subagents work.
func (c *conversation) LiveTurnActive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, active := c.reconnectedActiveThreads[c.threadID]
	return active || c.reconnectedBusy
}
