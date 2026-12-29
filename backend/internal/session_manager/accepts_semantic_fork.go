package sessionmanager

import (
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// AcceptsSemantic says whether SendSemantic would try to give rec a message. It
// goes by the row alone and starts nothing.
func (m *Manager) AcceptsSemantic(rec domain.SessionRecord) bool {
	return domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat || m.semanticTerminalRefusal(rec) == nil
}

func (m *Manager) semanticTerminalRefusal(rec domain.SessionRecord) error {
	if rec.Metadata.RuntimeLaunchID == "" {
		return errors.Errorf("%w: session has no active runtime launch", ErrSemanticDeliveryNotAttempted)
	}
	if !m.harnessSemanticAcceptance(rec.Harness) {
		return ErrSemanticDeliveryNotAttempted
	}
	return nil
}
