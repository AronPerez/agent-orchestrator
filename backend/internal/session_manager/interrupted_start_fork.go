package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// openTurnStore reads which turns of a chat an agent was handed and has not finished.
type openTurnStore interface {
	conversationSettingsStore
	ListVisibleRunningTurnProviderIDs(ctx context.Context, conversationID string) ([]string, error)
}

// settleInterruptedStart ends a start the service did not live to finish. Once the
// agent was handed a message only the bookkeeping was left, so the start is over and
// the startup check takes the session from there. Any other start failed.
func (m *Manager) settleInterruptedStart(ctx context.Context, rec domain.SessionRecord) error {
	handed, err := m.startHandedOverAMessage(ctx, rec)
	if err != nil {
		return err
	}
	if !handed {
		_, err := m.setProvisionState(ctx, rec.ID, domain.SessionProvisionFailed,
			"Orchestrator restarted before this session finished starting")
		return err
	}
	// The checklist goes first: a session that reads ready has no unfinished step.
	if len(rec.ProvisionSteps) > 0 {
		now := m.clock()
		for i := range rec.ProvisionSteps {
			if step := &rec.ProvisionSteps[i]; step.Status != domain.SessionProvisionStepDone {
				step.Status, step.EndedAt = domain.SessionProvisionStepDone, &now
			}
		}
		if err := m.store.SetSessionProvisionSteps(ctx, rec.ID, rec.ProvisionSteps, now); err != nil {
			return errors.Errorf("finish the start checklist: %w", err)
		}
	}
	_, err = m.setProvisionState(ctx, rec.ID, domain.SessionProvisionReady, "")
	return err
}

// startHandedOverAMessage reports an open turn an agent was given. The agent's
// conversation id alone does not say so: a prepared task has one before it is sent,
// and a retried start has the one of the attempt before it.
func (m *Manager) startHandedOverAMessage(ctx context.Context, rec domain.SessionRecord) (bool, error) {
	store, ok := m.store.(openTurnStore)
	if !ok || rec.Metadata.ProviderConversationID == "" {
		return false, nil
	}
	conversation, err := store.ConversationForSession(ctx, rec.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		return false, nil
	}
	if err != nil {
		return false, errors.Errorf("read the chat of an interrupted start: %w", err)
	}
	open, err := store.ListVisibleRunningTurnProviderIDs(ctx, conversation.ID)
	if err != nil {
		return false, errors.Errorf("read the open turns of an interrupted start: %w", err)
	}
	return len(open) > 0, nil
}
