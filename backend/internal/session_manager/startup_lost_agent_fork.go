package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// ChatLostAgentSettler is a ChatLauncher that can close what a gone agent left open.
type ChatLostAgentSettler interface {
	SettleLostAgent(ctx context.Context, id domain.SessionID) error
}

// recordAgentLost records a chat whose host the start check found gone: what it
// left open is closed, as for any other stop, and its agent reads exited. A
// failed close does not stop that; the next resume closes it.
func (m *Manager) recordAgentLost(ctx context.Context, rec domain.SessionRecord) error {
	if chat, ok := m.chat.(ChatLostAgentSettler); ok {
		if err := chat.SettleLostAgent(ctx, rec.ID); err != nil {
			m.logger.Warn("reconcile: the work of a lost agent could not be closed", "sessionID", rec.ID, "error", err)
		}
	}
	return m.recordAgentExited(ctx, rec)
}
