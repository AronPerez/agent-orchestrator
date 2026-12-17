package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func (m *Manager) checkPendingTrackerIntakeTerminal(ctx context.Context, rec domain.SessionRecord, owner domain.TrackerIntakeRecoveryReservation) error {
	m.setTrackerIntakeReaperFence(rec.ID)
	if !trackerIntakeRuntimeReservationMatchesSession(rec, owner) {
		return errors.Errorf("pending tracker intake runtime does not match the published owner: %w", ports.ErrRuntimeProbeInconclusive)
	}
	handle := runtimeHandle(rec.Metadata)
	if !rec.RuntimeReleased() {
		proof := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: handle, SessionID: rec.ID, Generation: rec.Metadata.RuntimeLaunchID, NativeIdentity: rec.Metadata.AgentSessionID})
		if proof.Liveness == ports.FencedAlive {
			return nil
		}
		if proof.Liveness != ports.FencedDead {
			return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		alive, err := m.runtime.IsAlive(ctx, handle)
		if err != nil || alive && proof.Reason != ports.FencedReasonExactExited && rec.Activity.State != domain.ActivityExited {
			return errors.Errorf("pending tracker intake terminal host remains unresolved: %w", ports.ErrRuntimeProbeInconclusive)
		}
	}
	if err := m.ensureTrackerIntakePriorRuntimeStopped(ctx, rec, owner, false, handle.ID, rec.Metadata.RuntimeLaunchID); err != nil {
		return err
	}
	if err := m.releaseTerminalRuntime(ctx, rec); err != nil {
		return err
	}
	if err := m.recordAgentExited(ctx, rec); err != nil {
		return err
	}
	if owner.DeliveryPossible {
		if err := m.store.CommitStoppedTrackerIntakeSession(ctx, rec.ID, m.clock()); err != nil {
			return err
		}
		return m.refreshTrackerIntakeReaperFence(ctx, rec.ID)
	}
	return m.markTrackerIntakeCapacityReleasedAfterRuntimeStop(ctx, rec.ID, handle.ID, rec.Metadata.RuntimeLaunchID)
}
