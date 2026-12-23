package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// BackgroundStartLimit is how long a background session start may take.
const BackgroundStartLimit = asyncChatSpawnBudget

// DecisionAnswerHeld reports an operation holding the session, in memory or only in its durable record.
func (m *Manager) DecisionAnswerHeld(ctx context.Context, id domain.SessionID) (bool, error) {
	if m.SessionMutationInProgress(id) {
		return true, nil
	}
	return m.hasActiveInterfaceTransition(ctx, id)
}

type decisionChatReceipts interface {
	DecisionAnswerReceipt(context.Context, domain.SessionID, string, string) (bool, error)
}

// DecisionAnswerUnsent reports that nothing of this delivery reached the agent's provider.
func (m *Manager) DecisionAnswerUnsent(ctx context.Context, id domain.SessionID, message, deliveryID string) (bool, error) {
	receipts, ok := m.chat.(decisionChatReceipts)
	if !ok {
		return false, nil
	}
	accepted, err := receipts.DecisionAnswerReceipt(ctx, id, message, "decision:"+deliveryID)
	// Both say the chat already holds a message under this ID.
	if errors.Is(err, ports.ErrDeliveryUnconfirmed) || errors.Is(err, domain.ErrClientMessageConflict) {
		return false, nil
	}
	return err == nil && !accepted, err
}
