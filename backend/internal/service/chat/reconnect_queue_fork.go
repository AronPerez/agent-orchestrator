package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type settledTurnStore interface {
	LatestSettledTurnState(context.Context, string) (domain.TurnState, error)
}

// resumeAfterLiveReconnect picks up what a daemon that stopped between a turn's
// end and the next drain left to do on an idle agent: nothing else starts those
// waiting messages. Only a completed turn releases them, as when one ends. A
// failed or stopped turn leaves them held, and stores no hold to say so.
func (c *Controller) resumeAfterLiveReconnect(ctx context.Context) {
	if c.busy() {
		return
	}
	if c.reconnectReleasesQueue(ctx) {
		// The drain refreshes a stale endpoint first, then sends.
		c.triggerDrain()
		return
	}
	// Refreshes a stale endpoint without sending anything.
	c.tryTriggerEndpointRefresh()
}

func (c *Controller) reconnectReleasesQueue(ctx context.Context) bool {
	if agent, ok := c.conv.(ports.ChatLiveTurnReporter); ok && agent.LiveTurnActive() {
		return false
	}
	store, ok := c.store.(settledTurnStore)
	if !ok {
		return false
	}
	state, err := store.LatestSettledTurnState(ctx, c.conversation.ID)
	if err != nil {
		c.log.Error("chat start: read the last turn after reconnect", "session", c.sessionID, "error", err)
		return false
	}
	return state == "" || state == domain.TurnStateCompleted
}
