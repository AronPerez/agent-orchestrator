package sessionmanager

import (
	"context"
	"sync"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// StopAgentsForQuit releases processes without terminating sessions or removing
// worktrees. An agent stopped mid-turn is recorded so the next launch resumes
// it (see ResumeAfterQuit).
func (m *Manager) StopAgentsForQuit(ctx context.Context) error {
	return m.stopAgentsForQuit(ctx, nil)
}

// StopOrchestratorsForQuit is StopAgentsForQuit restricted to orchestrator
// sessions, used by forced daemon stop after workers have been torn down.
func (m *Manager) StopOrchestratorsForQuit(ctx context.Context) error {
	return m.stopAgentsForQuit(ctx, func(rec domain.SessionRecord) bool {
		return rec.Kind == domain.KindOrchestrator
	})
}

func (m *Manager) stopAgentsForQuit(ctx context.Context, keep func(domain.SessionRecord) bool) error {
	records, err := m.store.ListAllSessions(ctx)
	if err != nil {
		return errors.Errorf("stop agents for quit: %w", err)
	}
	errs := make(chan error, len(records))
	var workers sync.WaitGroup
	for _, rec := range records {
		if rec.IsTerminated || rec.IsTaskPreparation {
			continue
		}
		if keep != nil && !keep(rec) {
			continue
		}
		workers.Go(func() {
			release, shellErr := m.suspendShellTerminals(ctx, rec.ID)
			if release != nil {
				defer release()
			}
			reviewErr := m.teardownReviewerTerminal(ctx, rec.ID)
			// A killed chat keeps its markers: this may be the computer restart it waits for.
			waits := rec.Activity.State == domain.ActivityExited && m.needsComputerRestart(rec.ID)
			// Markers first, so a crash during the stop still brings the
			// session back. A failed record only costs the automatic resume,
			// never the quit. An orchestrator running at the quit is started
			// again at the next launch; one a person had stopped is not.
			if rec.Kind == domain.KindOrchestrator && rec.Activity.State != domain.ActivityExited && rec.HibernatedAt == nil {
				if err := m.noteStartAfterRestart(rec.ID); err != nil && m.logger != nil {
					m.logger.Warn("record an orchestrator to start after restart", "sessionID", rec.ID, "error", err)
				}
			} else if !waits {
				m.clearStartAfterRestart(rec.ID)
			}
			// A session not mid-turn now drops a marker an earlier quit left.
			if rec.Activity.State == domain.ActivityActive {
				if err := m.noteResumeAfterQuit(rec.ID); err != nil && m.logger != nil {
					m.logger.Warn("record a session to resume after quit", "sessionID", rec.ID, "error", err)
				}
			} else if !waits {
				m.clearResumeAfterQuit(rec.ID)
			}
			var stopErr error
			if rec.Activity.State == domain.ActivityExited {
				// A disconnected controller can still have a surviving provider host.
				if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat || rec.Metadata.RuntimeHandleID != "" {
					stopErr = m.releaseTerminalRuntime(ctx, rec)
					if stopErr == nil {
						stopErr = m.stopAgentController(ctx, rec)
					}
				}
			} else {
				_, stopErr = m.exitAgent(ctx, rec.ID, true, false)
				if errors.Is(stopErr, ErrAgentExited) {
					stopErr = nil
				}
			}
			if err := errors.Join(shellErr, stopFailures(rec, reviewErr, stopErr)); err != nil {
				errs <- errors.Errorf("stop agent %s for quit: %w", rec.ID, err)
			}
		})
	}
	workers.Wait()
	close(errs)
	var failures []error
	for err := range errs {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// stopFailures says which of a session's agents did not stop, so a hung
// reviewer does not read as its worker.
func stopFailures(rec domain.SessionRecord, reviewErr, agentErr error) error {
	return errors.Join(
		stopFailure("reviewer of session "+string(rec.ID), reviewErr),
		stopFailure(string(rec.Kind)+" "+string(rec.ID), agentErr),
	)
}

func stopFailure(who string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		// Also the shared limit running out before this one was asked, or
		// looked for, so the text must hold without a hung process.
		return errors.Errorf("%s was not confirmed stopped in time: any process it has may still be running, and a chat whose process is frozen stays blocked until that process wakes or the computer restarts: %w", who, err)
	default:
		return errors.Errorf("stop %s: %w", who, err)
	}
}
