package lifecycle

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func (m *Manager) completeTicketAgentExit(ctx context.Context, rec domain.SessionRecord, signal ports.ActivitySignal) error {
	if !signal.Valid || signal.State != domain.ActivityExited || signal.SubagentID != "" ||
		(signal.Event != "process-exited" && signal.Event != "process-failed") ||
		domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat || signal.LaunchID == "" || signal.LaunchID != rec.Metadata.RuntimeLaunchID {
		return nil
	}
	m.operationGateMu.RLock()
	gate := m.operationGate
	m.operationGateMu.RUnlock()
	if completion, ok := gate.(interface {
		SessionAgentExited(context.Context, domain.SessionRecord) error
	}); ok {
		return completion.SessionAgentExited(ctx, rec)
	}
	return nil
}
