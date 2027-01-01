package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// exitStoppedAgent is exitAgent for a session that reads exited. Its chat's agent
// may have outlived the host: that one is ended, and only then is the chat kept
// from starting by itself. A quit ends such an agent on its own path.
func (m *Manager) exitStoppedAgent(ctx context.Context, rec domain.SessionRecord, stopTurn, cancelRestart bool) (domain.SessionRecord, error) {
	if !cancelRestart || !m.StoppedAgentMayRun(rec) {
		return domain.SessionRecord{}, errors.Errorf("exit agent %s: %w", rec.ID, ErrAgentExited)
	}
	if !stopTurn {
		return domain.SessionRecord{}, ErrTransferAgentBusy // Nobody can tell whether it works.
	}
	if err := m.endLostAgent(ctx, rec); err != nil {
		m.logger.Warn("exit agent: the agent of a stopped session is not proven gone", "sessionID", rec.ID, "error", err)
		return domain.SessionRecord{}, errors.Errorf("exit agent %s: %w: %w", rec.ID, ErrRestartRequired, err)
	}
	if err := errors.Join(m.dropAccountMoveResume(ctx, rec.ID), m.cancelRestart(rec.ID)); err != nil {
		return rec, errors.Errorf("exit agent %s: cancel restart: %w", rec.ID, err)
	}
	return rec, nil
}

// endLostAgent ends the agent that outlived the host of rec, a chat that reads
// exited, and closes what it left open once it is proven gone. The caller holds
// the session's exit operation.
func (m *Manager) endLostAgent(ctx context.Context, rec domain.SessionRecord) error {
	err := m.stopAgentController(ctx, rec)
	if m.agentMayStillRun(rec) {
		return errors.Join(errors.Errorf("session %s: %w", rec.ID, errStoppedAgentMayRun), err)
	}
	m.settleLostAgent(ctx, rec.ID)
	return nil
}

// settleStopWithoutHost returns the result err of a stop, after a look whether
// the chat's host had died before it. Nobody closed then what its agent left
// open. That is done here once the agent is gone, and the stop did not fail.
func (m *Manager) settleStopWithoutHost(ctx context.Context, rec domain.SessionRecord, err error) error {
	if err != nil && m.agentMayStillRun(rec) && m.chat != nil && !m.chat.HasLiveChatController(rec.ID) {
		return errors.Join(ErrRestartRequired, err)
	}
	_, hostExited := persistenthost.OnlyHostExited(err)
	sharedHostKilled := err == nil && m.needsComputerRestart(rec.ID) // That is no error.
	if !sharedHostKilled && (!hostExited || m.agentMayStillRun(rec)) {
		return err
	}
	m.settleLostAgent(ctx, rec.ID)
	return nil
}
