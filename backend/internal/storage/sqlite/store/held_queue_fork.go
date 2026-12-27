package store

import (
	"context"
	"database/sql"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// LastPromptedTurnFailed reports whether the last turn to end on the active
// branch lineage, of those that carried a prompt, failed.
func (s *Store) LastPromptedTurnFailed(ctx context.Context, conversationID string) (bool, error) {
	state, err := s.conversationReader(ctx).SelectLastEndedPromptedTurnState(ctx, conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.Errorf("select last ended turn of %s: %w", conversationID, err)
	}
	return state == domain.TurnStateFailed, nil
}
