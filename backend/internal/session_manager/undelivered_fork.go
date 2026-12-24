package sessionmanager

import "github.com/aoagents/agent-orchestrator/backend/internal/domain"

// Archiving reports that id is being ended, which closes its work before the
// session is marked terminated.
func (m *Manager) Archiving(id domain.SessionID) bool {
	m.agentOpMu.Lock()
	defer m.agentOpMu.Unlock()
	return m.agentOperations[id] == agentOperationKill
}
