package sessionmanager

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func (m *Manager) checkStartupTrackerIntakeRuntime(ctx context.Context, rec domain.SessionRecord) (bool, error) {
	m.startupTrackerIntakeMu.Lock()
	owner, captured := m.startupTrackerIntakeOwners[rec.ID]
	m.startupTrackerIntakeMu.Unlock()
	if !captured && rec.IssueID != "" {
		var err error
		owner, captured, err = m.store.GetFailedTrackerIntakeRecovery(ctx, rec.ID)
		if err != nil {
			m.fenceStatusRecoveryFromReaper(rec.ID)
			return true, err
		}
	}
	handle := runtimeHandle(rec.Metadata)
	launchID := strings.TrimSpace(rec.Metadata.RuntimeLaunchID)
	if !captured || rec.RuntimeReleased() || launchID == "" ||
		strings.TrimSpace(owner.RuntimeLaunchID) != launchID ||
		!trackerIntakeHandleReserved(owner.RuntimeHandleIDs, handle.ID) {
		return false, nil
	}
	lastReason := ports.FencedReasonProbeFailed
	for range 2 {
		if ctx.Err() != nil {
			break
		}
		proof := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{
			Handle: handle, SessionID: rec.ID, Generation: launchID,
			NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID),
		})
		lastReason = proof.Reason
		if proof.Liveness == ports.FencedDead {
			if alive, err := m.runtime.IsAlive(ctx, handle); err == nil && !alive {
				return false, nil
			}
		}
		if proof.Liveness == ports.FencedAlive {
			if alive, err := m.runtime.IsAlive(ctx, handle); err == nil && alive {
				return true, nil
			}
		}
	}
	m.fenceStatusRecoveryFromReaper(rec.ID)
	return true, errors.Errorf("verify startup tracker intake runtime ownership (%s): %w", lastReason, ports.ErrRuntimeProbeInconclusive)
}
