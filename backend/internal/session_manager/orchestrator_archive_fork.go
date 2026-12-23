package sessionmanager

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

type unsentGoalStore interface {
	conversationSettingsStore
	CleanupOwnedControllerWork(ctx context.Context, session domain.SessionID, conversationID, generation string, keepHeldQueue bool, now time.Time) (bool, error)
}

// dropUnsentGoals fails what an archived orchestrator never received, which a retired controller can no longer do.
func (m *Manager) dropUnsentGoals(ctx context.Context, rec domain.SessionRecord) error {
	st, ok := m.store.(unsentGoalStore)
	if !ok || rec.Metadata.ControllerGeneration != "" || rec.ProvisionState.WithDefault() != domain.SessionProvisionReady {
		return nil
	}
	conversation, err := st.ConversationForSession(ctx, rec.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil
	}
	if err != nil {
		return errors.Errorf("load conversation: %w", err)
	}
	_, err = st.CleanupOwnedControllerWork(ctx, rec.ID, conversation.ID, "", false, m.clock())
	return err
}

// passExitedHost goes on past a gone host. No stop was confirmed, so none is recorded.
func (m *Manager) passExitedHost(ctx context.Context, rec domain.SessionRecord, hostPID int, cause error, archiving bool, retire func() error) error {
	m.logger.Warn("chat host exited without proving its agent ended; stopping the orchestrator anyway",
		"sessionID", rec.ID, "hostPid", hostPID, "error", cause)
	if !archiving {
		return nil
	}
	if err := retire(); err != nil {
		return err
	}
	rec.Metadata.ControllerGeneration = ""
	return m.dropUnsentGoals(ctx, rec)
}
