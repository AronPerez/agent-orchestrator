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
	proof := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: handle, SessionID: rec.ID, Generation: rec.Metadata.RuntimeLaunchID, NativeIdentity: rec.Metadata.AgentSessionID})
	if proof.Liveness == ports.FencedAlive && proof.Reason == ports.FencedReasonExactMatch {
		return nil
	}
	if proof.Liveness != ports.FencedDead || (proof.Reason != ports.FencedReasonExactAbsent && proof.Reason != ports.FencedReasonExactExited && proof.Reason != ports.FencedReasonBackendAbsent) {
		return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	if err := m.markTrackerIntakeCapacityReleased(ctx, rec.ID); err != nil {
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
