package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// finishEndedTurnText ends the messages left open in the turns of session that have
// ended. A turn's own end does that; ending the work of an agent that is gone does
// not go through it. Their text stays.
func finishEndedTurnText(ctx context.Context, q *gen.Queries, session domain.SessionID, now time.Time) error {
	if err := q.FinishMessagesOfEndedTurns(ctx, gen.FinishMessagesOfEndedTurnsParams{
		UpdatedAt: now, HandledBySessionID: session,
	}); err != nil {
		return errors.Errorf("finish messages of ended turns for %s: %w", session, err)
	}
	return nil
}

// finishEndedReviewTurnText is finishEndedTurnText for a reviewer's chat.
func finishEndedReviewTurnText(ctx context.Context, q *gen.Queries, conversationID string, review sql.NullString, now time.Time) error {
	if err := q.FinishMessagesOfEndedReviewTurns(ctx, gen.FinishMessagesOfEndedReviewTurnsParams{
		UpdatedAt: now, ConversationID: conversationID, ReviewID: review,
	}); err != nil {
		return errors.Errorf("finish messages of ended reviewer turns for %s: %w", review.String, err)
	}
	return nil
}

// finishTurnText ends the messages left open in one turn of a conversation.
func finishTurnText(ctx context.Context, q *gen.Queries, conversationID, turnID string, now time.Time) error {
	if err := q.SettleStreamingConversationMessagesForTurn(ctx, gen.SettleStreamingConversationMessagesForTurnParams{
		UpdatedAt: now, ConversationID: conversationID, TurnID: sql.NullString{String: turnID, Valid: true},
	}); err != nil {
		return errors.Errorf("finish messages of turn %s: %w", turnID, err)
	}
	return nil
}
