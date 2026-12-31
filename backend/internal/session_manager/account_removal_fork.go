package sessionmanager

import (
	"context"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var errStoppedAgentMayRun = errors.New("the agent of a stopped session may still run")

// endAgentForRemoval ends rec's agent, also one that outlived its chat's host:
// its session reads exited already, yet it may work in the account's folder. Such
// an agent leaves its chat's work open, which is closed once it is proven gone.
func (m *Manager) endAgentForRemoval(ctx context.Context, rec domain.SessionRecord) error {
	if rec.Activity.State != domain.ActivityExited {
		_, err := m.ExitAgent(ctx, rec.ID)
		switch _, hostExited := persistenthost.OnlyHostExited(err); {
		case hostExited && !m.agentMayStillRun(rec):
			m.settleLostAgent(ctx, rec.ID)
			return errors.Join(m.recordAgentExited(ctx, rec), m.cancelRestart(rec.ID))
		case err == nil && m.needsComputerRestart(rec.ID):
			m.settleLostAgent(ctx, rec.ID) // Its shared host was killed, which is no error.
		case !errors.Is(err, ErrAgentExited):
			return err
		}
	}
	if !m.agentMayStillRun(rec) {
		return nil
	}
	if err := m.beginAgentOperation(ctx, rec.ID, agentOperationExit); err != nil {
		return err
	}
	defer m.endAgentOperation(rec.ID, agentOperationExit)
	err := m.stopAgentController(ctx, rec)
	if m.agentMayStillRun(rec) {
		return errors.Join(errors.Errorf("session %s: %w", rec.ID, errStoppedAgentMayRun), err)
	}
	m.settleLostAgent(ctx, rec.ID)
	return nil
}

func (m *Manager) agentMayStillRun(rec domain.SessionRecord) bool {
	if domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
		return false
	}
	mayRun, damaged := persistenthost.MayStillRun(m.dataDir, string(rec.ID))
	if damaged && !mayRun {
		m.logger.Warn("remove account: a chat's host record is damaged, so its agent cannot be looked for", "sessionID", rec.ID)
	}
	return mayRun
}

// removalRefusal joins why an account must stay. It is marked when every agent in
// the way belongs to a session that reads stopped, which nobody can stop again.
func removalRefusal(errs []error) error {
	running := func(err error) bool { return !errors.Is(err, errStoppedAgentMayRun) }
	if len(errs) > 0 && !slices.ContainsFunc(errs, running) {
		errs = append(errs, ports.ErrAgentAccountStopUnproven)
	}
	return errors.Join(errs...)
}
