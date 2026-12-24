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

// ChatOutputFlusher is a ChatLauncher that batches streamed output before writing it.
type ChatOutputFlusher interface {
	FlushChatOutput(ctx context.Context, id domain.SessionID)
}

// flushOutputBudget bounds that write: a hung agent can hold up the chat's writer.
const flushOutputBudget = 2 * time.Second

// flushChatOutput writes what the agent already sent, which a retired controller can no longer do.
func (m *Manager) flushChatOutput(ctx context.Context, id domain.SessionID) {
	if chat, ok := m.chat.(ChatOutputFlusher); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushOutputBudget)
		defer cancel()
		chat.FlushChatOutput(ctx, id)
	}
}

// dropUnsentGoals fails what an archived orchestrator never received, which a retired controller can no longer do.
// It runs even when the request is gone, and writes only while no controller has claimed the retired session.
func (m *Manager) dropUnsentGoals(ctx context.Context, rec domain.SessionRecord) error {
	st, ok := m.store.(unsentGoalStore)
	if !ok || rec.ProvisionState.WithDefault() != domain.SessionProvisionReady {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	conversation, err := st.ConversationForSession(ctx, rec.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil
	}
	if err != nil {
		return errors.Errorf("load conversation: %w", err)
	}
	// Retiring cleared the generation. A worker was then given one of its own.
	var generation string
	if rec.Kind != domain.KindOrchestrator {
		current, err := m.getRecord(ctx, rec.ID)
		if err != nil {
			return err
		}
		generation = current.Metadata.ControllerGeneration
	}
	_, err = st.CleanupOwnedControllerWork(ctx, rec.ID, conversation.ID, generation, false, m.clock())
	return err
}

// passExitedHost goes on past a gone host. No stop was confirmed, so none is recorded.
func (m *Manager) passExitedHost(rec domain.SessionRecord, hostPID int, cause error) {
	m.logger.Warn("chat host was killed and its agent is gone; stopping the orchestrator",
		"sessionID", rec.ID, "hostPid", hostPID, "error", cause)
}
