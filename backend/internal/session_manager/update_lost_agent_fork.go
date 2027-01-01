package sessionmanager

import (
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// StoppedAgentMayRun reports whether rec reads stopped while its chat's agent
// may still run, because that agent outlived its host. An update must not
// replace the program under it. It is asked often, so a damaged record, which
// names no agent, is not logged here.
func (m *Manager) StoppedAgentMayRun(rec domain.SessionRecord) bool {
	if rec.Activity.State != domain.ActivityExited || rec.IsTerminated || rec.IsTaskPreparation || rec.HibernatedAt != nil ||
		domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
		return false
	}
	mayRun, _ := persistenthost.MayStillRun(m.dataDir, string(rec.ID))
	return mayRun
}
