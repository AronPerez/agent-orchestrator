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

func (m *Manager) failedTrackerIntakeReapNeedsFence(ctx context.Context, rec domain.SessionRecord, owner domain.TrackerIntakeRecoveryReservation) bool {
	if owner.DeliveryPossible || owner.ControllerPossible || owner.RelaunchPublished || strings.TrimSpace(owner.ControllerGeneration) != "" || trackerIntakeRuntimeTeardownOutstanding(owner) {
		return true
	}
	handles := uniqueTrackerIntakeHandles(owner.RuntimeHandleIDs)
	launch := strings.TrimSpace(owner.RuntimeLaunchID)
	if len(handles) == 0 {
		return launch != ""
	}
	if launch == "" {
		return true
	}
	for _, id := range handles {
		if id == strings.TrimSpace(rec.Metadata.RuntimeHandleID) {
			return true
		}
		proof := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: id}, SessionID: rec.ID, Generation: launch, NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID)})
		if proof.Liveness != ports.FencedDead || (proof.Reason != ports.FencedReasonExactAbsent && proof.Reason != ports.FencedReasonExactExited && proof.Reason != ports.FencedReasonBackendAbsent) {
			return true
		}
		if alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: id}); err != nil || alive {
			return true
		}
	}
	return false
}

func (m *Manager) fenceFailedTrackerIntakeSeed(ctx context.Context, rec domain.SessionRecord) (bool, error) {
	if rec.IssueID == "" {
		return false, nil
	}
	owner, failed, err := m.store.GetFailedTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil {
		m.fenceStatusRecoveryFromReaper(rec.ID)
		return true, errors.Errorf("check failed tracker intake seed %s: %w", rec.ID, err)
	}
	if !failed {
		return false, nil
	}
	if strings.TrimSpace(owner.WorkspacePath) == "" && !owner.WorkspaceCreationIntent && !trackerIntakeHasRuntimeEvidence(rec, owner) && !owner.ControllerPossible && strings.TrimSpace(owner.ControllerGeneration) == "" {
		return false, nil
	}
	m.fenceStatusRecoveryFromReaper(rec.ID)
	return true, errors.Errorf("check session %s: unpublished tracker intake resources remain reserved: %w", rec.ID, ports.ErrRuntimeProbeInconclusive)
}

func (m *Manager) checkFailedTrackerIntakeKillOwner(ctx context.Context, rec domain.SessionRecord) error {
	if rec.IssueID == "" {
		return nil
	}
	owner, failed, err := m.store.GetFailedTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil {
		m.fenceStatusRecoveryFromReaper(rec.ID)
		return err
	}
	if !failed {
		return nil
	}
	handles := uniqueTrackerIntakeHandles(owner.RuntimeHandleIDs)
	runtimeReserved := len(handles) != 0 || strings.TrimSpace(owner.RuntimeLaunchID) != "" || trackerIntakeRuntimeTeardownOutstanding(owner)
	runtimeReleased := owner.CapacityReleased && strings.TrimSpace(owner.RuntimeLaunchID) != "" && len(handles) != 0 && len(trackerIntakeUnreleasedRuntimeHandles(owner)) == 0 && !trackerIntakeRuntimeTeardownOutstanding(owner)
	runtimePublished := domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat && len(handles) == 1 && trackerIntakeRuntimeReservationMatchesSession(rec, owner) && !trackerIntakeRuntimeTeardownOutstanding(owner)
	controllerReserved := owner.ControllerPossible || strings.TrimSpace(owner.ControllerGeneration) != ""
	controllerReleased := owner.CapacityReleased && strings.TrimSpace(owner.ControllerGeneration) != "" && strings.TrimSpace(owner.ControllerGeneration) == strings.TrimSpace(owner.ReleasedControllerGeneration)
	controllerPublished := domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat && trackerIntakeChatReservationMatchesSession(rec, owner)
	workspaceUnpublished := (strings.TrimSpace(owner.WorkspacePath) != "" && strings.TrimSpace(owner.WorkspacePath) != strings.TrimSpace(rec.Metadata.WorkspacePath)) ||
		(owner.WorkspaceCreationIntent && strings.TrimSpace(rec.Metadata.WorkspacePath) == "") ||
		(strings.TrimSpace(owner.WorkspaceRepoPath) != "" && strings.TrimSpace(owner.WorkspaceRepoPath) != strings.TrimSpace(rec.Metadata.WorkspaceRepoPath)) ||
		(strings.TrimSpace(owner.Branch) != "" && strings.TrimSpace(owner.Branch) != strings.TrimSpace(rec.Metadata.Branch))
	if workspaceUnpublished || (runtimeReserved && !runtimePublished && !runtimeReleased) ||
		(controllerReserved && !controllerPublished && !controllerReleased) ||
		(owner.DeliveryPossible && !runtimePublished && !runtimeReleased && !controllerPublished && !controllerReleased) {
		m.fenceStatusRecoveryFromReaper(rec.ID)
		return errors.Errorf("failed tracker intake resources remain reserved: %w", ports.ErrRuntimeProbeInconclusive)
	}
	return nil
}
