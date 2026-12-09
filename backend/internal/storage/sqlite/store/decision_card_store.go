package store

import (
	"context"
	"database/sql"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// ListPendingDecisionCards returns every decision card still waiting for an
// answer, across conversations.
func (s *Store) ListPendingDecisionCards(ctx context.Context) ([]domain.DecisionCardRef, error) {
	rows, err := s.qr.ListPendingDecisionCards(ctx)
	if err != nil {
		return nil, errors.Errorf("list pending decision cards: %w", err)
	}
	out := make([]domain.DecisionCardRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, domain.DecisionCardRef{ConversationID: row.ConversationID, RequestID: row.RequestID})
	}
	return out, nil
}

// ConversationActivityByRequest returns the activity a request id names in one
// conversation, whatever its status.
func (s *Store) ConversationActivityByRequest(
	ctx context.Context,
	conversationID, requestID string,
) (domain.ConversationActivity, bool, error) {
	row, err := s.qr.SelectConversationActivityByRequest(ctx, gen.SelectConversationActivityByRequestParams{
		ConversationID: conversationID, RequestID: requestID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ConversationActivity{}, false, nil
	}
	if err != nil {
		return domain.ConversationActivity{}, false, errors.Errorf("select activity %s: %w", requestID, err)
	}
	return activityToDomain(row), true, nil
}

// pendingDecisionCardsBefore returns a conversation's waiting decision cards
// older than the given sequence, oldest first.
func (s *Store) pendingDecisionCardsBefore(ctx context.Context, conversationID string, before int64) ([]domain.ConversationActivity, error) {
	rows, err := s.qr.SelectPendingDecisionCards(ctx, conversationID)
	if err != nil {
		return nil, errors.Errorf("select pending decision cards: %w", err)
	}
	var out []domain.ConversationActivity
	for _, row := range rows {
		if row.Sequence < before {
			out = append(out, activityToDomain(row))
		}
	}
	return out, nil
}
