package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// BackgroundStartLimit is how long a background session start may take.
const BackgroundStartLimit = asyncChatSpawnBudget

// DecisionAnswerHeld reports an operation holding the session, in memory or only in its durable record.
func (m *Manager) DecisionAnswerHeld(ctx context.Context, id domain.SessionID) bool {
	if m.SessionMutationInProgress(id) {
		return true
	}
	active, err := m.hasActiveInterfaceTransition(ctx, id)
	return err == nil && active
}
