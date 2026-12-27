package store

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// FinishLostTurnlessText ends the messages and the reasoning an agent process that
// is gone wrote outside any turn. No turn's end would, and their text stays.
func (s *Store) FinishLostTurnlessText(ctx context.Context, conversationID string, now time.Time) error {
	q, unlock := s.conversationWriter(ctx)
	defer unlock()
	if err := q.FinishLostTurnlessMessages(ctx, gen.FinishLostTurnlessMessagesParams{
		UpdatedAt: now, ConversationID: conversationID,
	}); err != nil {
		return errors.Errorf("finish lost messages in %s: %w", conversationID, err)
	}
	if err := q.FailLostTurnlessReasoning(ctx, gen.FailLostTurnlessReasoningParams{
		UpdatedAt: now, ConversationID: conversationID,
	}); err != nil {
		return errors.Errorf("finish lost reasoning in %s: %w", conversationID, err)
	}
	return nil
}
