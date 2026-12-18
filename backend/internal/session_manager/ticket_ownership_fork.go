package sessionmanager

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type ticketOwnershipAction int

const (
	ticketObserve ticketOwnershipAction = iota
	ticketStop
	ticketRelaunch
	ticketCleanup
	ticketSeed
	ticketDiscardSeed
	ticketReap
)

func (m *Manager) checkTicketOwnership(ctx context.Context, id domain.SessionID, action ticketOwnershipAction, targets ...ports.WorkspaceInfo) (domain.TrackerIntakeOwnership, bool, error) {
	o, found, err := m.store.GetTrackerIntakeOwnership(ctx, id)
	if err != nil {
		m.fenceStatusRecoveryFromReaper(id)
		return o, found, err
	}
	if !found || !o.RequiresResourceProof() {
		return o, false, nil
	}
	if action != ticketObserve && o.Session == nil {
		return o, true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	if action == ticketSeed && !o.CanDiscardSeed() {
		m.setTrackerIntakeReaperFence(id)
		return o, true, errors.Errorf("ticket seed still reserves a workspace: %w", ports.ErrRuntimeProbeInconclusive)
	}
	workspaceMatches := o.WorkspaceMatches()
	if len(targets) > 0 {
		ws := targets[0]
		r := o.Recovery
		if r.CleanupConfirmed {
			r.WorkspacePath, r.WorkspaceRepoPath, r.Branch = "", "", ""
		}
		row := o.Session
		workspaceMatches = row != nil && row.ID == id && row.ProjectID == o.ProjectID && row.IssueID == o.IssueID &&
			(ws.SessionID == "" || ws.SessionID == id) && (ws.ProjectID == "" || ws.ProjectID == o.ProjectID) &&
			(r.WorkspacePath == "" || r.WorkspacePath == ws.Path) && (row.Metadata.WorkspacePath == "" || row.Metadata.WorkspacePath == ws.Path) &&
			(r.WorkspaceRepoPath == "" || r.WorkspaceRepoPath == ws.RepoPath) && (r.Branch == "" || r.Branch == ws.Branch) && (row.Metadata.WorkspaceRepoPath == "" || row.Metadata.WorkspaceRepoPath == ws.RepoPath) && (row.Metadata.Branch == "" || row.Metadata.Branch == ws.Branch)
	}
	if action != ticketObserve && action != ticketSeed && action != ticketDiscardSeed && action != ticketReap && !workspaceMatches {
		m.fenceStatusRecoveryFromReaper(id)
		return o, true, errors.Errorf("ticket workspace ownership remains unresolved: %w", ports.ErrRuntimeProbeInconclusive)
	}
	if action == ticketRelaunch {
		if handled, err := m.checkTicketInPlaceResume(ctx, o); handled {
			return o, true, err
		}
	}
	proof := o.Recovery
	for _, owner := range o.Owners() {
		if owner.Released {
			continue
		}
		if owner.Unknown && action == ticketObserve && o.Session != nil && o.Recovery.ControllerPossible && domain.NormalizeSessionMode(o.Session.Mode) == domain.SessionModeChat && o.Session.Metadata.ControllerGeneration != "" && o.Session.Metadata.ProviderConversationID != "" {
			m.fenceStatusRecoveryFromReaper(id)
			continue
		}
		if owner.Unknown {
			m.fenceStatusRecoveryFromReaper(id)
			return o, true, errors.Errorf("ticket owner identity is incomplete: %w", ports.ErrRuntimeProbeInconclusive)
		}
		if owner.Controller != "" {
			if !o.IsCurrent(owner) || m.chat == nil {
				m.fenceStatusRecoveryFromReaper(id)
				return o, true, errors.WithStack(ports.ErrChatRecoveryInconclusive)
			}
			if action != ticketStop && action != ticketObserve {
				return o, true, errors.WithStack(ports.ErrChatRecoveryInconclusive)
			}
			continue
		}
		attempts := 1
		if action == ticketObserve {
			attempts = 2
		}
		accepted := false
		var reason string
		for range attempts {
			probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: owner.HandleID}, SessionID: id, Generation: owner.LaunchID})
			reason = string(probe.Reason)
			exactDead := probe.Liveness == ports.FencedDead && (probe.Reason == ports.FencedReasonExactAbsent || probe.Reason == ports.FencedReasonExactExited || probe.Reason == ports.FencedReasonBackendAbsent)
			if exactDead {
				alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: owner.HandleID})
				if err == nil && (!alive || (action == ticketStop && probe.Reason != ports.FencedReasonBackendAbsent && ticketUnpublishedPendingOwner(o, owner))) {
					if !alive {
						proof = ticketCompletedOwner(proof, owner)
					}
					accepted = true
					break
				}
			}
			if probe.Liveness == ports.FencedAlive && probe.Reason == ports.FencedReasonExactMatch && o.IsCurrent(owner) && (action == ticketStop || action == ticketObserve || (action == ticketReap && ticketReapTargetsRow(o, owner))) {
				if action == ticketObserve {
					alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: owner.HandleID})
					if err != nil || !alive {
						continue
					}
				}
				m.setTrackerIntakeReaperFence(id)
				accepted = true
				break
			}
		}
		if !accepted {
			m.fenceStatusRecoveryFromReaper(id)
			return o, true, errors.Errorf("ticket runtime ownership remains unresolved (%s): %w", reason, ports.ErrRuntimeProbeInconclusive)
		}
	}
	if action == ticketStop || action == ticketCleanup {
		path := o.Recovery.WorkspacePath
		if o.Session != nil && o.Session.Metadata.WorkspacePath != "" {
			path = o.Session.Metadata.WorkspacePath
		}
		if len(targets) > 0 {
			path = targets[0].Path
		}
		if path != "" {
			reserved, err := m.ticketWorkspaceReserved(ctx, o.ProjectID, path, id)
			if err != nil {
				return o, true, err
			}
			if reserved {
				return o, true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
			}
		}
	}
	if action != ticketObserve && !reflect.DeepEqual(proof.CompletedOwners, o.Recovery.CompletedOwners) {
		if err := m.store.RecordTrackerIntakeOwnerProofs(ctx, o, proof); err != nil {
			return o, true, err
		}
		after, stillFound, readErr := m.store.GetTrackerIntakeOwnership(ctx, id)
		if readErr != nil {
			return o, true, readErr
		}
		if !stillFound || !ticketOwnershipProofMatches(o, proof, after) {
			return o, true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		o = after
	}
	if action != ticketObserve {
		current, stillFound, err := m.store.GetTrackerIntakeOwnership(ctx, id)
		if err != nil {
			return o, true, err
		}
		if !stillFound || !reflect.DeepEqual(o, current) {
			return o, true, errors.Errorf("ticket owner changed during proof: %w", ports.ErrRuntimeProbeInconclusive)
		}
	}
	return o, true, nil
}

func (m *Manager) checkStartupTrackerIntakeRuntime(ctx context.Context, rec domain.SessionRecord) (bool, error) {
	o, found, err := m.checkTicketOwnership(ctx, rec.ID, ticketObserve)
	if err != nil {
		return true, err
	}
	if !found {
		return false, nil
	}
	fresh := false
	for _, owner := range o.Owners() {
		if owner.Released {
			continue
		}
		if owner.Controller != "" {
			return true, nil
		}
		fresh = true
		probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: owner.HandleID}, SessionID: rec.ID, Generation: owner.LaunchID, NativeIdentity: strings.TrimSpace(rec.Metadata.AgentSessionID)})
		if probe.Liveness == ports.FencedAlive && probe.Reason == ports.FencedReasonExactMatch {
			m.fenceStatusRecoveryFromReaper(rec.ID)
			return true, nil
		}
		if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited && probe.Reason != ports.FencedReasonBackendAbsent) {
			return true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
	}
	if fresh {
		if err := m.markTrackerIntakeCapacityReleased(ctx, rec.ID); err != nil {
			return true, err
		}
	}
	return false, nil
}

func (m *Manager) ticketWorkspaceReserved(ctx context.Context, project domain.ProjectID, path string, except domain.SessionID) (bool, error) {
	pending, err := m.store.ListPendingTrackerIntakeClaims(ctx)
	if err != nil {
		return false, err
	}
	handled, err := m.store.ListTrackerIntakeHandled(ctx, project)
	if err != nil {
		return false, err
	}
	reserved := func(id domain.SessionID, r domain.TrackerIntakeRecoveryReservation) bool {
		return id != except && !r.CleanupConfirmed && strings.TrimSpace(r.WorkspacePath) != "" && normalizeWorkspacePath(r.WorkspacePath) == normalizeWorkspacePath(path)
	}
	for _, claim := range pending {
		if claim.ProjectID == project && reserved(claim.SessionID, claim.Recovery) {
			return true, nil
		}
	}
	for _, claim := range handled {
		if (claim.Recovery.Failed != "" || len(claim.Recovery.StoppedAgents) > 0) && reserved(claim.SessionID, claim.Recovery) {
			return true, nil
		}
	}
	return false, nil
}

func ticketWorkspaceRecord(rec domain.SessionRecord, owner domain.TrackerIntakeRecoveryReservation) domain.SessionRecord {
	if owner.CleanupConfirmed {
		return rec
	}
	if rec.Metadata.WorkspacePath == "" {
		rec.Metadata.WorkspacePath = owner.WorkspacePath
	}
	if rec.Metadata.WorkspaceRepoPath == "" {
		rec.Metadata.WorkspaceRepoPath = owner.WorkspaceRepoPath
	}
	if rec.Metadata.Branch == "" {
		rec.Metadata.Branch = owner.Branch
	}
	return rec
}

func (m *Manager) stopFailedTicketRuntimes(ctx context.Context, id domain.SessionID) error {
	owner, found, err := m.checkTicketOwnership(ctx, id, ticketStop)
	if err != nil || !found {
		return err
	}
	for _, candidate := range owner.Owners() {
		if candidate.Released || candidate.Controller != "" || !owner.IsCurrent(candidate) {
			continue
		}
		if _, _, err := m.checkTicketOwnership(ctx, id, ticketStop); err != nil {
			return err
		}
		if err := m.destroySessionRuntime(ctx, ports.RuntimeHandle{ID: candidate.HandleID}); err != nil {
			return err
		}
		if err := m.recordTicketStoppedRuntime(ctx, id, candidate.HandleID, candidate.LaunchID); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) confirmFailedTicketCleanup(ctx context.Context, id domain.SessionID) error {
	owner, found, err := m.checkTicketOwnership(ctx, id, ticketCleanup)
	if err != nil {
		return err
	}
	if !found || !owner.RequiresResourceProof() || owner.HoldsCapacity() {
		return nil
	}
	proof := owner.Recovery
	proof.CleanupConfirmed = true
	return m.store.RecordTrackerIntakeOwnerProofs(ctx, owner, proof)
}

func (m *Manager) reapFailedTicketOwners(ctx context.Context, id domain.SessionID) (bool, error) {
	owner, found, err := m.store.GetTrackerIntakeOwnership(ctx, id)
	if err != nil {
		return true, err
	}
	if !found || owner.Recovery.Failed == "" {
		return false, nil
	}
	owner, _, err = m.checkTicketOwnership(ctx, id, ticketReap)
	if err != nil {
		return true, err
	}
	for _, candidate := range owner.Owners() {
		if candidate.Released || candidate.Controller != "" {
			continue
		}
		alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: candidate.HandleID})
		if err != nil {
			return true, err
		}
		if !alive {
			continue
		}
		current, _, err := m.checkTicketOwnership(ctx, id, ticketReap)
		if err != nil {
			return true, err
		}
		if !reflect.DeepEqual(owner, current) {
			return true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		if err := m.destroySessionRuntime(ctx, ports.RuntimeHandle{ID: candidate.HandleID}); err != nil {
			return true, err
		}
		if err := m.recordTicketStoppedRuntime(ctx, id, candidate.HandleID, candidate.LaunchID); err != nil {
			return true, err
		}
	}
	if owner.HoldsCapacity() {
		return true, m.markTrackerIntakeCapacityReleased(ctx, id)
	}
	return true, nil
}

func ticketReapTargetsRow(o domain.TrackerIntakeOwnership, target domain.TrackerIntakeOwner) bool {
	if o.Session == nil || !o.Session.IsTerminated || !o.IsCurrent(target) {
		return false
	}
	reservation := o
	reservation.Session = nil
	for _, owner := range reservation.Owners() {
		if owner.Released {
			continue
		}
		if owner.Unknown || (owner.HandleID == target.HandleID && owner.LaunchID == target.LaunchID) {
			return false
		}
	}
	return true
}

func ticketUnpublishedPendingOwner(o domain.TrackerIntakeOwnership, target domain.TrackerIntakeOwner) bool {
	if !o.Pending || o.Recovery.Failed != "" || o.Recovery.CapacityReleased || o.Session == nil || o.Session.IsTerminated || domain.NormalizeSessionMode(o.Session.Mode) == domain.SessionModeChat {
		return false
	}
	row := o.Session.Metadata
	if row.RuntimeHandleID != "" || row.RuntimeLaunchID != "" || row.ControllerGeneration != "" || o.Recovery.WorkspacePath == "" {
		return false
	}
	owners := o.Owners()
	return len(owners) == 1 && !target.Unknown && owners[0] == target && o.IsCurrent(target)
}

func ticketOwnershipProofMatches(before domain.TrackerIntakeOwnership, proof domain.TrackerIntakeRecoveryReservation, after domain.TrackerIntakeOwnership) bool {
	expected := before.WithOwnerProof(proof)
	originalRaw, newRaw := map[string]any{}, map[string]any{}
	if before.RecoveryState != "" && json.Unmarshal([]byte(before.RecoveryState), &originalRaw) != nil {
		return false
	}
	data, err := json.Marshal(before.OwnerProofPatch(proof))
	if err != nil {
		return false
	}
	var patch map[string]any
	if json.Unmarshal(data, &patch) != nil {
		return false
	}
	for key, value := range patch {
		if value == nil {
			delete(originalRaw, key)
		} else {
			originalRaw[key] = value
		}
	}
	if after.RecoveryState != "" && json.Unmarshal([]byte(after.RecoveryState), &newRaw) != nil {
		return false
	}
	expected.RecoveryState = ""
	after.RecoveryState = ""
	return reflect.DeepEqual(expected, after) && (before.RecoveryState == "" || reflect.DeepEqual(originalRaw, newRaw))
}
