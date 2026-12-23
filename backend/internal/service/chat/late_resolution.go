package chat

import "context"

func (c *Controller) setTurnEndedSinceRequest(ended bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turnEndedSinceRequest = ended
}

// Stop can end a turn before the provider reports its open request closed.
func (c *Controller) workEndedBeforeResolution(ctx context.Context, event string) bool {
	c.mu.Lock()
	turnEnded := c.turnEndedSinceRequest
	c.mu.Unlock()
	if !turnEnded {
		return false
	}
	// A Codex child turn can outlive the primary turn and still be waiting on its own answer.
	running, err := c.store.ListVisibleRunningTurnProviderIDs(ctx, c.conversation.ID)
	if err != nil {
		c.log.Debug("chat running-turn check failed",
			"session", c.sessionID, "event", event, "error", err)
		return true
	}
	return len(running) == 0
}
