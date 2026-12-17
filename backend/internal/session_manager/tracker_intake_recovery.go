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

func trackerIntakeBackendAbsentTeardownAllowed(
	rec domain.SessionRecord,
	reservation domain.TrackerIntakeRecoveryReservation,
	owner trackerIntakeRuntimeOwner,
) bool {
	if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat || !reservation.CapacityReleased {
		return false
	}
	rowHandleID := strings.TrimSpace(rec.Metadata.RuntimeHandleID)
	rowLaunchID := strings.TrimSpace(rec.Metadata.RuntimeLaunchID)
	reservedOwner := strings.TrimSpace(reservation.RuntimeLaunchID) == owner.launchID &&
		trackerIntakeHandleReserved(reservation.RuntimeHandleIDs, owner.handleID)
	releasedLaunchID := strings.TrimSpace(reservation.ReleasedRuntimeLaunchID)
	releasedRowOwner := releasedLaunchID != "" && releasedLaunchID == owner.launchID &&
		rowHandleID == owner.handleID && rowLaunchID == owner.launchID
	if !reservedOwner && !releasedRowOwner {
		return false
	}
	if releasedLaunchID == "" || releasedLaunchID == owner.launchID {
		return true
	}
	// Older releases could copy the stopped row generation into the capacity
	// proof after separately probing an interrupted reserved generation. A scoped
	// replacement keeps that row out of this teardown. Otherwise the row must be
	// absent or retain the exact released generation so it is fenced separately.
	if reservation.RuntimeTeardownReservationOnly {
		return true
	}
	if rowHandleID == "" && rowLaunchID == "" {
		return true
	}
	return rowHandleID != "" && rowLaunchID == releasedLaunchID
}

func trackerIntakeUnreleasedRuntimeHandles(reservation domain.TrackerIntakeRecoveryReservation) []string {
	handles := uniqueTrackerIntakeHandles(reservation.RuntimeHandleIDs)
	remaining := make([]string, 0, len(handles))
	for _, handleID := range handles {
		if !trackerIntakeRuntimeHandleReleased(reservation, handleID, reservation.RuntimeLaunchID) {
			remaining = append(remaining, handleID)
		}
	}
	return remaining
}

func trackerIntakeRuntimeHandleReleased(
	reservation domain.TrackerIntakeRecoveryReservation,
	handleID, launchID string,
) bool {
	return reservation.CapacityReleased &&
		strings.TrimSpace(launchID) != "" &&
		strings.TrimSpace(reservation.ReleasedRuntimeLaunchID) == strings.TrimSpace(launchID) &&
		trackerIntakeHandleReserved(reservation.ReleasedRuntimeHandleIDs, handleID)
}

func trackerIntakeRuntimeHandleTeardownRecorded(
	reservation domain.TrackerIntakeRecoveryReservation,
	handleID, launchID string,
) bool {
	launchID = strings.TrimSpace(launchID)
	if launchID == "" {
		return false
	}
	released := strings.TrimSpace(reservation.ReleasedRuntimeLaunchID) == launchID &&
		trackerIntakeHandleReserved(reservation.ReleasedRuntimeHandleIDs, handleID)
	completed := strings.TrimSpace(reservation.RuntimeTeardownCompletedLaunchID) == launchID &&
		trackerIntakeHandleReserved(reservation.RuntimeTeardownCompletedHandleIDs, handleID)
	return released || completed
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
	controllerStopped bool,
	stoppedRuntimeHandleID, stoppedRuntimeLaunchID string,
) error {
	if trackerIntakeRuntimeTeardownOutstanding(reservation) {
		return errors.Errorf("pending tracker intake runtime teardown must finish before relaunch: %w",
			ports.ErrRuntimeProbeInconclusive)
	}
	type candidate struct {
		handleID string
		launchID string
	}
	candidates := make([]candidate, 0, len(reservation.RuntimeHandleIDs)+1)
	seen := make(map[string]struct{}, len(reservation.RuntimeHandleIDs)+1)
	stoppedRuntimeHandleID = strings.TrimSpace(stoppedRuntimeHandleID)
	stoppedRuntimeLaunchID = strings.TrimSpace(stoppedRuntimeLaunchID)
	stoppedRuntimeMatched := false
	add := func(handleID, launchID string, released bool) error {
		handleID = strings.TrimSpace(handleID)
		launchID = strings.TrimSpace(launchID)
		if handleID != "" && launchID != "" &&
			handleID == stoppedRuntimeHandleID && launchID == stoppedRuntimeLaunchID {
			stoppedRuntimeMatched = true
			return nil
		}
		if released {
			return nil
		}
		if handleID == "" || launchID == "" {
			return errors.Errorf("pending tracker intake runtime has incomplete ownership evidence: %w", ports.ErrRuntimeProbeInconclusive)
		}
		key := handleID + "\x00" + launchID
		if _, ok := seen[key]; ok {
			return nil
		}
		seen[key] = struct{}{}
		candidates = append(candidates, candidate{handleID: handleID, launchID: launchID})
		return nil
	}

	reservedLaunchID := strings.TrimSpace(reservation.RuntimeLaunchID)
	reservedHandles := uniqueTrackerIntakeHandles(reservation.RuntimeHandleIDs)
	reservedRuntimeReleased := reservation.CapacityReleased && reservedLaunchID != "" && len(reservedHandles) != 0 &&
		len(trackerIntakeUnreleasedRuntimeHandles(reservation)) == 0
	reservedControllerGeneration := strings.TrimSpace(reservation.ControllerGeneration)
	reservedControllerReleased := reservation.CapacityReleased && reservedControllerGeneration != "" &&
		strings.TrimSpace(reservation.ReleasedControllerGeneration) == reservedControllerGeneration
	if len(reservedHandles) == 0 && reservedLaunchID != "" && !reservedRuntimeReleased {
		return errors.Errorf("pending tracker intake runtime has no handle fence: %w", ports.ErrRuntimeProbeInconclusive)
	}
	for _, handleID := range reservedHandles {
		if err := add(handleID, reservedLaunchID, reservedRuntimeReleased); err != nil {
			return err
		}
	}

	rowHandleID := strings.TrimSpace(rec.Metadata.RuntimeHandleID)
	rowLaunchID := strings.TrimSpace(rec.Metadata.RuntimeLaunchID)
	rowReleased := rec.RuntimeReleased() || (reservedRuntimeReleased && rowLaunchID == reservedLaunchID)
	if rowHandleID != "" || rowLaunchID != "" {
		// Spawn rollback clears the published handle after destroying it but keeps
		// its launch ID for history. When the reservation still owns handles for
		// that same generation, those candidates are the complete fence and must
		// all be probed; the handle-less row does not describe another owner.
		rowCoveredByReservation := rowHandleID == "" && rowLaunchID != "" &&
			rowLaunchID == reservedLaunchID && len(reservedHandles) != 0
		if !rowCoveredByReservation {
			if err := add(rowHandleID, rowLaunchID, rowReleased); err != nil {
				return err
			}
		}
	}
	chatOwnerStopped := controllerStopped && reservation.ControllerPossible
	if len(candidates) == 0 && ((!controllerStopped && reservation.ControllerPossible) ||
		(!chatOwnerStopped && !stoppedRuntimeMatched && (reservation.DeliveryPossible || reservation.RelaunchPublished))) &&
		!reservedRuntimeReleased && !reservedControllerReleased {
		return errors.Errorf("pending tracker intake runtime has no probeable owner: %w", ports.ErrRuntimeProbeInconclusive)
	}

	for _, owner := range candidates {
		probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{
			Handle: ports.RuntimeHandle{ID: owner.handleID}, SessionID: rec.ID,
			Generation: owner.launchID, NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID),
		})
		switch probe.Liveness {
		case ports.FencedDead:
			continue
		case ports.FencedAlive:
			return errors.Errorf("pending tracker intake runtime %s generation %s is still alive: %w",
				owner.handleID, owner.launchID, ErrAgentNotExited)
		default:
			return errors.Errorf("pending tracker intake runtime %s generation %s remains unresolved (%s): %w",
				owner.handleID, owner.launchID, probe.Reason, ports.ErrRuntimeProbeInconclusive)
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

func trackerIntakeRuntimeOwnerStillReserved(
	rec domain.SessionRecord,
	reservation domain.TrackerIntakeRecoveryReservation,
	owner trackerIntakeRuntimeOwner,
) bool {
	reserved := strings.TrimSpace(reservation.RuntimeLaunchID) == owner.launchID &&
		trackerIntakeHandleReserved(reservation.RuntimeHandleIDs, owner.handleID)
	row := strings.TrimSpace(rec.Metadata.RuntimeHandleID) == owner.handleID &&
		strings.TrimSpace(rec.Metadata.RuntimeLaunchID) == owner.launchID
	return reserved || row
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
	controllerGeneration := strings.TrimSpace(reservation.ControllerGeneration)
	controllerReleased := reservation.CapacityReleased && controllerGeneration != "" &&
		strings.TrimSpace(reservation.ReleasedControllerGeneration) == controllerGeneration
	if reservation.ControllerPossible && !controllerReleased {
		return errors.Errorf("pending tracker intake Chat controller remains unresolved")
	}
	checkpoint := reservation
	if pendingOwner, pending, err := trackerIntakePendingRuntimeTeardown(checkpoint); err != nil {
		return err
	} else if pending {
		rowHandleID := strings.TrimSpace(rec.Metadata.RuntimeHandleID)
		rowLaunchID := strings.TrimSpace(rec.Metadata.RuntimeLaunchID)
		if !rec.IsTerminated && rowHandleID == pendingOwner.handleID && rowLaunchID != "" && rowLaunchID != pendingOwner.launchID {
			return errors.Errorf("pending tracker intake teardown handle %s now belongs to generation %s",
				pendingOwner.handleID, rowLaunchID)
		}
		if !trackerIntakeRuntimeOwnerStillReserved(rec, checkpoint, pendingOwner) {
			return errors.Errorf("pending tracker intake runtime teardown no longer matches a reserved owner")
		}
		ref := ports.FencedRuntimeRef{
			Handle: ports.RuntimeHandle{ID: pendingOwner.handleID}, SessionID: rec.ID,
			Generation: pendingOwner.launchID, NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID),
		}
		if err := m.stopSourceRuntime(ctx, ref); err != nil {
			return errors.Errorf("resume pending tracker intake runtime teardown %s: %w", pendingOwner.handleID, err)
		}
		checkpoint, err = m.completeTrackerIntakeRuntimeTeardown(ctx, rec.ID, checkpoint, pendingOwner)
		if err != nil {
			return err
		}
	}

	owners := make([]trackerIntakeRuntimeOwner, 0, len(checkpoint.RuntimeHandleIDs)+1)
	seen := make(map[string]struct{}, len(reservation.RuntimeHandleIDs)+1)
	add := func(handleID, launchID string) error {
		handleID = strings.TrimSpace(handleID)
		launchID = strings.TrimSpace(launchID)
		if trackerIntakeRuntimeHandleTeardownRecorded(checkpoint, handleID, launchID) {
			return nil
		}
		if handleID == "" || launchID == "" {
			return errors.Errorf("pending tracker intake runtime has incomplete ownership evidence")
		}
		key := handleID + "\x00" + launchID
		if _, ok := seen[key]; ok {
			return nil
		}
		seen[key] = struct{}{}
		owners = append(owners, trackerIntakeRuntimeOwner{handleID: handleID, launchID: launchID})
		return nil
	}

	reservedLaunchID := strings.TrimSpace(checkpoint.RuntimeLaunchID)
	reservedHandles := uniqueTrackerIntakeHandles(checkpoint.RuntimeHandleIDs)
	if len(reservedHandles) == 0 && reservedLaunchID != "" {
		return errors.Errorf("pending tracker intake runtime has no handle fence")
	}
	for _, handleID := range reservedHandles {
		if err := add(handleID, reservedLaunchID); err != nil {
			return err
		}
	}
	rowHandleID := strings.TrimSpace(rec.Metadata.RuntimeHandleID)
	rowLaunchID := strings.TrimSpace(rec.Metadata.RuntimeLaunchID)
	if (rowHandleID != "" || rowLaunchID != "") && !rec.RuntimeReleased() {
		if err := add(rowHandleID, rowLaunchID); err != nil {
			return err
		}
	}
	if len(owners) == 0 {
		completedTeardown := (strings.TrimSpace(checkpoint.ReleasedRuntimeLaunchID) != "" &&
			len(uniqueTrackerIntakeHandles(checkpoint.ReleasedRuntimeHandleIDs)) != 0) ||
			(strings.TrimSpace(checkpoint.RuntimeTeardownCompletedLaunchID) != "" &&
				len(uniqueTrackerIntakeHandles(checkpoint.RuntimeTeardownCompletedHandleIDs)) != 0)
		if (checkpoint.DeliveryPossible || reservedLaunchID != "") && !completedTeardown {
			return errors.Errorf("pending tracker intake native identity has no runtime fence")
		}
		return nil
	}
	for _, owner := range owners {
		ref := ports.FencedRuntimeRef{
			Handle: ports.RuntimeHandle{ID: owner.handleID}, SessionID: rec.ID,
			Generation: owner.launchID, NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID),
		}
		probe := m.runtime.ProbeFencedRuntime(ctx, ref)
		shouldDestroy := probe.Liveness == ports.FencedDead || probe.Liveness == ports.FencedAlive
		if probe.Liveness == ports.FencedUnknown && probe.Reason == ports.FencedReasonBackendAbsent &&
			trackerIntakeBackendAbsentTeardownAllowed(rec, checkpoint, owner) {
			// The prior release format cannot distinguish a successful Kill from a
			// dead child whose terminal host survived, and a completed rollback can
			// lose its release checkpoint. Destroy is idempotent and is the only
			// operation that can prove this exact outer owner gone; checkpoint its
			// identity first and fail closed if teardown cannot confirm it.
			shouldDestroy = true
		}
		if shouldDestroy {
			// FencedDead proves the exact managed child absent, not the terminal
			// host absent. Destroy is idempotent and must settle that outer owner
			// before Kill releases capacity or touches the workspace.
			var err error
			checkpoint, err = m.beginTrackerIntakeRuntimeTeardown(ctx, rec.ID, checkpoint, owner)
			if err != nil {
				return err
			}
			if err := m.stopSourceRuntime(ctx, ref); err != nil {
				return errors.Errorf("stop pending tracker intake runtime %s: %w", owner.handleID, err)
			}
			checkpoint, err = m.completeTrackerIntakeRuntimeTeardown(ctx, rec.ID, checkpoint, owner)
			if err != nil {
				return err
			}
			continue
		}
		return errors.Errorf("pending tracker intake runtime %s remains unresolved: %s", owner.handleID, probe.Reason)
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
