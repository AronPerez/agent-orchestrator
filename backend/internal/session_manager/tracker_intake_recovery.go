package sessionmanager

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const trackerIntakeWorkspaceCreationFence = "tracker-intake-creation-intent"

func (m *Manager) setTrackerIntakeReaperFence(id domain.SessionID) {
	m.trackerIntakeRecoveryMu.Lock()
	defer m.trackerIntakeRecoveryMu.Unlock()
	if m.trackerIntakeReaperFenced == nil {
		m.trackerIntakeReaperFenced = make(map[domain.SessionID]struct{})
	}
	m.trackerIntakeReaperFenced[id] = struct{}{}
}

func (m *Manager) clearTrackerIntakeReaperFence(id domain.SessionID) {
	m.trackerIntakeRecoveryMu.Lock()
	delete(m.trackerIntakeReaperFenced, id)
	m.trackerIntakeRecoveryMu.Unlock()
}

func (m *Manager) trackerIntakeReaperFenceActive(id domain.SessionID) bool {
	m.trackerIntakeRecoveryMu.Lock()
	defer m.trackerIntakeRecoveryMu.Unlock()
	_, fenced := m.trackerIntakeReaperFenced[id]
	return fenced
}

// refreshTrackerIntakeReaperFence mirrors the durable pending state after a
// reconciliation attempt. A successful owner probe does not necessarily
// settle the claim: a live published owner, for example, must stay fenced from
// the ordinary reaper until a later pass proves that exact generation stopped.
func (m *Manager) refreshTrackerIntakeReaperFence(ctx context.Context, id domain.SessionID) error {
	_, pending, err := m.store.GetPendingTrackerIntakeRecovery(ctx, id)
	if err != nil {
		return errors.Errorf("refresh tracker intake reaper fence %s: %w", id, err)
	}
	if pending {
		m.setTrackerIntakeReaperFence(id)
	} else {
		m.clearTrackerIntakeReaperFence(id)
	}
	return nil
}

func trackerIntakeRuntimeTeardownPending(reservation domain.TrackerIntakeRecoveryReservation) bool {
	return strings.TrimSpace(reservation.RuntimeTeardownHandleID) != "" ||
		strings.TrimSpace(reservation.RuntimeTeardownLaunchID) != ""
}

func trackerIntakeRuntimeTeardownOutstanding(reservation domain.TrackerIntakeRecoveryReservation) bool {
	return trackerIntakeRuntimeTeardownPending(reservation) ||
		reservation.RuntimeTeardownReservationOnly ||
		strings.TrimSpace(reservation.RuntimeTeardownCompletedLaunchID) != "" ||
		len(uniqueTrackerIntakeHandles(reservation.RuntimeTeardownCompletedHandleIDs)) != 0
}

func trackerIntakeHasRuntimeEvidence(rec domain.SessionRecord, reservation domain.TrackerIntakeRecoveryReservation) bool {
	return strings.TrimSpace(rec.Metadata.RuntimeHandleID) != "" ||
		strings.TrimSpace(rec.Metadata.RuntimeLaunchID) != "" ||
		len(uniqueTrackerIntakeHandles(reservation.RuntimeHandleIDs)) != 0 ||
		strings.TrimSpace(reservation.RuntimeLaunchID) != "" ||
		trackerIntakeRuntimeTeardownOutstanding(reservation) || reservation.DeliveryPossible
}

// ensureTrackerIntakePriorRuntimeStopped keeps a relaunch from replacing the
// only durable fence for a possibly-live earlier generation.
func (m *Manager) ensureTrackerIntakePriorRuntimeStopped(
	ctx context.Context,
	rec domain.SessionRecord,
	reservation domain.TrackerIntakeRecoveryReservation,
	_ bool,
	_, _ string,
) error {
	o := domain.TrackerIntakeOwnership{ProjectID: rec.ProjectID, IssueID: rec.IssueID, SessionID: rec.ID, Recovery: reservation}
	if rec.ProjectID != "" {
		o.Session = &rec
	}
	for _, owner := range o.Owners() {
		if owner.Released {
			continue
		}
		if owner.Unknown {
			return errors.Errorf("tracker intake owner is incomplete: %w", ports.ErrRuntimeProbeInconclusive)
		}
		if owner.Controller != "" {
			return errors.Errorf("tracker intake controller remains unresolved: %w", ports.ErrRuntimeProbeInconclusive)
		}

		probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: owner.HandleID}, SessionID: rec.ID, Generation: owner.LaunchID, NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID)})
		if probe.Liveness == ports.FencedAlive {
			return errors.Errorf("tracker intake owner is alive: %w", ErrAgentNotExited)
		}
		if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited && probe.Reason != ports.FencedReasonBackendAbsent) {
			return errors.Errorf("tracker intake owner remains unresolved (%s): %w", probe.Reason, ports.ErrRuntimeProbeInconclusive)
		}
		alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: owner.HandleID})
		if err != nil || alive {
			return errors.Errorf("tracker intake supervisor remains unresolved: %w", ports.ErrRuntimeProbeInconclusive)
		}
	}
	return nil
}

type trackerIntakeRuntimeOwner struct {
	handleID string
	launchID string
}

func trackerIntakePendingRuntimeTeardown(
	reservation domain.TrackerIntakeRecoveryReservation,
) (trackerIntakeRuntimeOwner, bool, error) {
	handleID := strings.TrimSpace(reservation.RuntimeTeardownHandleID)
	launchID := strings.TrimSpace(reservation.RuntimeTeardownLaunchID)
	if handleID == "" && launchID == "" {
		return trackerIntakeRuntimeOwner{}, false, nil
	}
	if handleID == "" || launchID == "" {
		return trackerIntakeRuntimeOwner{}, true,
			errors.Errorf("pending tracker intake runtime teardown has incomplete ownership evidence")
	}
	return trackerIntakeRuntimeOwner{handleID: handleID, launchID: launchID}, true, nil
}

func (m *Manager) beginTrackerIntakeRuntimeTeardown(
	ctx context.Context,
	id domain.SessionID,
	reservation domain.TrackerIntakeRecoveryReservation,
	owner trackerIntakeRuntimeOwner,
) (domain.TrackerIntakeRecoveryReservation, error) {
	reservation.RuntimeTeardownHandleID = owner.handleID
	reservation.RuntimeTeardownLaunchID = owner.launchID
	reservation.RuntimeTeardownRestoreCapacity = reservation.CapacityReleased
	reservation.CapacityReleased = false
	if err := m.store.ReserveTrackerIntakeRecovery(ctx, id, reservation); err != nil {
		return reservation, errors.Errorf("checkpoint tracker intake runtime teardown intent: %w", err)
	}
	return reservation, nil
}

func (m *Manager) completeTrackerIntakeRuntimeTeardown(
	ctx context.Context,
	id domain.SessionID,
	reservation domain.TrackerIntakeRecoveryReservation,
	owner trackerIntakeRuntimeOwner,
) (domain.TrackerIntakeRecoveryReservation, error) {
	pending, ok, err := trackerIntakePendingRuntimeTeardown(reservation)
	if err != nil {
		return reservation, err
	}
	if !ok || pending != owner {
		return reservation, errors.Errorf("tracker intake runtime teardown checkpoint changed before completion")
	}
	if strings.TrimSpace(reservation.RuntimeLaunchID) == owner.launchID {
		remaining := make([]string, 0, len(reservation.RuntimeHandleIDs))
		for _, handleID := range uniqueTrackerIntakeHandles(reservation.RuntimeHandleIDs) {
			if handleID != owner.handleID {
				remaining = append(remaining, handleID)
			}
		}
		reservation.RuntimeHandleIDs = remaining
		if len(remaining) == 0 {
			reservation.RuntimeLaunchID = ""
		}
	}
	if strings.TrimSpace(reservation.RuntimeTeardownCompletedLaunchID) != owner.launchID {
		reservation.RuntimeTeardownCompletedHandleIDs = nil
	}
	reservation.RuntimeTeardownCompletedLaunchID = owner.launchID
	reservation.RuntimeTeardownCompletedHandleIDs = uniqueTrackerIntakeHandles(append(
		reservation.RuntimeTeardownCompletedHandleIDs, owner.handleID,
	))
	reservation = ticketCompletedOwner(reservation, domain.TrackerIntakeOwner{HandleID: owner.handleID, LaunchID: owner.launchID})
	reservation.CapacityReleased = reservation.RuntimeTeardownRestoreCapacity
	reservation.RuntimeTeardownHandleID = ""
	reservation.RuntimeTeardownLaunchID = ""
	reservation.RuntimeTeardownRestoreCapacity = false
	if err := m.store.ReserveTrackerIntakeRecovery(ctx, id, reservation); err != nil {
		return reservation, errors.Errorf("checkpoint completed tracker intake runtime teardown: %w", err)
	}
	return reservation, nil
}

// stopTrackerIntakeRuntimeOwners proves every candidate from the durable
// reservation absent or stops its exact launch. Each idempotent Destroy is
// bracketed by durable intent and completion checkpoints so a daemon exit or
// store failure cannot lose a successful teardown and strand an absent backend.
func (m *Manager) stopTrackerIntakeRuntimeOwners(
	ctx context.Context,
	rec domain.SessionRecord,
	reservation domain.TrackerIntakeRecoveryReservation,
) error {
	o, found, err := m.checkTicketOwnership(ctx, rec.ID, ticketStop)
	if err != nil || !found {
		return err
	}
	checkpoint := reservation
	for _, candidate := range o.Owners() {
		if candidate.Released {
			continue
		}
		if candidate.Unknown || candidate.Controller != "" {
			return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		if m.ticketRuntimeAbsent(ctx, rec.ID, candidate) {
			checkpoint = ticketCompletedOwner(checkpoint, candidate)
			if err := m.store.ReserveTrackerIntakeRecovery(ctx, rec.ID, checkpoint); err != nil {
				return err
			}
			continue
		}
		if !o.IsCurrent(candidate) {
			return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		if _, _, err = m.checkTicketOwnership(ctx, rec.ID, ticketStop); err != nil {
			return err
		}
		target := trackerIntakeRuntimeOwner{handleID: candidate.HandleID, launchID: candidate.LaunchID}
		checkpoint, err = m.beginTrackerIntakeRuntimeTeardown(ctx, rec.ID, checkpoint, target)
		if err != nil {
			return err
		}
		if err := m.stopSourceRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: target.handleID}, SessionID: rec.ID, Generation: target.launchID}); err != nil {
			return err
		}
		checkpoint, err = m.completeTrackerIntakeRuntimeTeardown(ctx, rec.ID, checkpoint, target)
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) trackerIntakeWorkspaceRows(ctx context.Context, rec domain.SessionRecord) ([]ports.WorkspaceRepoInfo, bool, error) {
	project, err := m.loadProject(ctx, rec.ProjectID)
	if err != nil {
		return nil, false, err
	}
	if project.Kind.WithDefault() != domain.ProjectKindWorkspace {
		return m.workspaceProjectRows(ctx, rec)
	}
	markers, err := m.store.ListSessionWorktrees(ctx, rec.ID)
	if err != nil {
		return nil, false, err
	}
	rows, err := m.workspaceProjectRestoreRowsFromMarkers(ctx, project, rec, markers)
	for i := range rows {
		if rows[i].BaseSHA == "" && rows[i].CreationSHA == "" {
			rows[i].BaseSHA = trackerIntakeWorkspaceCreationFence
		}
	}
	return rows, true, err
}

func trackerIntakeRecoveryForWorkspace(ws ports.WorkspaceInfo) domain.TrackerIntakeRecoveryReservation {
	return domain.TrackerIntakeRecoveryReservation{
		Branch:            ws.Branch,
		WorkspacePath:     ws.Path,
		WorkspaceRepoPath: ws.RepoPath,
	}
}

func trackerIntakeRecoveryForWorkspaceCreationIntent(ws ports.WorkspaceInfo) domain.TrackerIntakeRecoveryReservation {
	reservation := trackerIntakeRecoveryForWorkspace(ws)
	reservation.WorkspaceCreationIntent = strings.TrimSpace(ws.Path) != ""
	return reservation
}

func trackerIntakeWorkspaceInfo(rec domain.SessionRecord, reservation domain.TrackerIntakeRecoveryReservation) ports.WorkspaceInfo {
	info := workspaceInfo(rec)
	if reservation.WorkspaceCreationIntent && info.BaseSHA == "" {
		info.BaseSHA = trackerIntakeWorkspaceCreationFence
	}
	return info
}

func trackerIntakeCleanupHooksSafe(ws ports.WorkspaceInfo, project *ports.WorkspaceProjectInfo) bool {
	if ws.BaseSHA == trackerIntakeWorkspaceCreationFence {
		return false
	}
	if project == nil {
		return true
	}
	for _, repo := range project.Worktrees {
		if repo.BaseSHA == trackerIntakeWorkspaceCreationFence || repo.CreationSHA == trackerIntakeWorkspaceCreationFence {
			return false
		}
	}
	return true
}

func applyTrackerIntakeRecovery(rec domain.SessionRecord, reservation domain.TrackerIntakeRecoveryReservation) domain.SessionRecord {
	if rec.Metadata.Branch == "" {
		rec.Metadata.Branch = reservation.Branch
	}
	if rec.Metadata.WorkspacePath == "" {
		rec.Metadata.WorkspacePath = reservation.WorkspacePath
	}
	if rec.Metadata.WorkspaceRepoPath == "" {
		rec.Metadata.WorkspaceRepoPath = reservation.WorkspaceRepoPath
	}
	if reservation.RuntimeLaunchID != "" {
		rec.Metadata.RuntimeLaunchID = reservation.RuntimeLaunchID
	}
	return rec
}

func uniqueTrackerIntakeHandles(handles []string) []string {
	seen := make(map[string]struct{}, len(handles))
	unique := make([]string, 0, len(handles))
	for _, handle := range handles {
		handle = strings.TrimSpace(handle)
		if handle == "" {
			continue
		}
		if _, exists := seen[handle]; exists {
			continue
		}
		seen[handle] = struct{}{}
		unique = append(unique, handle)
	}
	return unique
}

func trackerIntakeHandleReserved(handles []string, candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	for _, handle := range handles {
		if strings.TrimSpace(handle) == candidate {
			return true
		}
	}
	return false
}

func trackerIntakeRuntimeReservationMatchesSession(rec domain.SessionRecord, reservation domain.TrackerIntakeRecoveryReservation) bool {
	launchID := strings.TrimSpace(reservation.RuntimeLaunchID)
	handleID := strings.TrimSpace(rec.Metadata.RuntimeHandleID)
	return launchID != "" && handleID != "" &&
		launchID == strings.TrimSpace(rec.Metadata.RuntimeLaunchID) &&
		trackerIntakeHandleReserved(reservation.RuntimeHandleIDs, handleID)
}

func trackerIntakeChatReservationMatchesSession(rec domain.SessionRecord, reservation domain.TrackerIntakeRecoveryReservation) bool {
	generation := strings.TrimSpace(reservation.ControllerGeneration)
	return generation != "" && generation == strings.TrimSpace(rec.Metadata.ControllerGeneration)
}
