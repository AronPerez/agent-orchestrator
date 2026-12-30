package store

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// FinishLostTurnlessWork ends the messages, the reasoning and the tools an agent
// process that is gone left open outside any turn. No turn's end would.
func (s *Store) FinishLostTurnlessWork(ctx context.Context, conversationID string, now time.Time) error {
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
	return failLostTurnlessTools(ctx, q, conversationID, now)
}

func failLostTurnlessTools(ctx context.Context, q *gen.Queries, conversationID string, now time.Time) error {
	if err := q.FailLostTurnlessTools(ctx, gen.FailLostTurnlessToolsParams{
		UpdatedAt: now, ConversationID: conversationID,
	}); err != nil {
		return errors.Errorf("fail lost tools in %s: %w", conversationID, err)
	}
	return nil
}
