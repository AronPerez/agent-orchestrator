package chat

import (
	"context"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// aheadOfAutomatic finds the user's message turnID behind queued messages that nobody
// typed, and the queue's order with it in front. It does not pass anything else: another
// message of the user's, a session's brief, or one that waits for another agent. One that
// waits for another agent itself does not pass either, since what it passed would go there.
func (c *Controller) aheadOfAutomatic(ctx context.Context, turnID string) (domain.QueuedTurn, []string, error) {
	queue, err := c.store.ListQueuedBatch(ctx, c.conversation.ID, 0)
	if err != nil {
		return domain.QueuedTurn{}, nil, err
	}
	at := slices.IndexFunc(queue, func(q domain.QueuedTurn) bool {
		return q.UserSent() || domain.IsSessionBrief(q.ClientMessageID) || q.ProviderSwitchJSON != ""
	})
	if at < 0 || queue[at].TurnID != turnID || domain.IsSessionBrief(queue[at].ClientMessageID) || queue[at].ProviderSwitchJSON != "" {
		return domain.QueuedTurn{}, nil, errors.Errorf("%w: %s", ErrTurnNotNextQueued, turnID)
	}
	typed := queue[at]
	return typed, queuedBatchIDs(slices.Insert(slices.Delete(queue, at, at+1), 0, typed)), nil
}
