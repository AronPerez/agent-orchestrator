package store

import (
	"context"
	"database/sql"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// LatestSettledTurnState is the state of the latest turn on the active branch
// lineage that is not rolled back, queued or cancelled, or "" when there is none.
func (s *Store) LatestSettledTurnState(ctx context.Context, conversationID string) (domain.TurnState, error) {
	row, err := s.conversationReader(ctx).SelectLatestSettledConversationTurn(ctx, conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", errors.Errorf("select latest settled turn of %s: %w", conversationID, err)
	}
	return row.State, nil
}
