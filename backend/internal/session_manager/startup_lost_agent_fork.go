package sessionmanager

import (
	"context"
	"os"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// ChatLostAgentSettler is a ChatLauncher that can close what a gone agent left open.
type ChatLostAgentSettler interface {
	SettleLostAgent(ctx context.Context, id domain.SessionID) error
}

// recordAgentLost records a chat whose host the start check found gone: what it
// left open is closed, as for any other stop, and its agent reads exited. A
// failed close does not stop that; the next resume closes it.
func (m *Manager) recordAgentLost(ctx context.Context, rec domain.SessionRecord) error {
	m.settleLostAgent(ctx, rec.ID)
	if m.needsComputerRestart(rec.ID) {
		m.keepTurnTimeOnMark(rec)
		m.keepStartMark(rec.ID)
	}
	return m.recordAgentExited(ctx, rec)
}

// settleLostAgent closes what id's agent left open. The agent is proven gone.
func (m *Manager) settleLostAgent(ctx context.Context, id domain.SessionID) {
	if chat, ok := m.chat.(ChatLostAgentSettler); ok {
		if err := chat.SettleLostAgent(ctx, id); err != nil {
			m.logger.Warn("the work of a lost agent could not be closed", "sessionID", id, "error", err)
		}
	}
}

// killedWithAgent reports that a start check failed with err because the chat's
// host was killed, and that its agent is proven gone too.
func (m *Manager) killedWithAgent(id domain.SessionID, err error) bool {
	return errors.Is(err, ports.ErrChatRecoveryInconclusive) && m.needsComputerRestart(id)
}

// needsComputerRestart reports a chat with nothing left running that still
// cannot start before the computer restarts.
func (m *Manager) needsComputerRestart(id domain.SessionID) bool {
	return persistenthost.KilledWithAgent(m.dataDir, string(id))
}

// keepTurnTimeOnMark dates the mark to resume an interrupted turn by the turn.
// Once the session reads exited, no later start notes that turn again.
func (m *Manager) keepTurnTimeOnMark(rec domain.SessionRecord) {
	at := rec.Activity.LastActivityAt
	if rec.Activity.State != domain.ActivityActive || at.IsZero() {
		return
	}
	if err := os.Chtimes(m.resumeAfterQuitPath(rec.ID), at, at); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.logger.Warn("reconcile: the mark to resume a killed agent keeps its time", "sessionID", rec.ID, "error", err)
	}
}

// keepStartMark notes in the mark to start an orchestrator that it waits for a
// computer restart, which may take any time. An older version reads only its age.
func (m *Manager) keepStartMark(id domain.SessionID) {
	path := m.startAfterRestartPath(id)
	if _, err := os.Stat(path); err != nil {
		return
	}
	if err := os.WriteFile(path, []byte("waits for a computer restart"), 0o600); err != nil {
		m.logger.Warn("reconcile: the mark to start a killed orchestrator keeps its time", "sessionID", id, "error", err)
	}
}
