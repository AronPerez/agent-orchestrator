package sessionmanager

import (
	"context"
	"reflect"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func ticketCompletedOwner(r domain.TrackerIntakeRecoveryReservation, owner domain.TrackerIntakeOwner) domain.TrackerIntakeRecoveryReservation {
	if !owner.Unknown && !r.HasStoppedOwner(owner.HandleID, owner.LaunchID, owner.Controller) {
		r.CompletedOwners = append(append([]domain.TrackerIntakeStoppedOwner(nil), r.CompletedOwners...), domain.TrackerIntakeStoppedOwner{HandleID: owner.HandleID, LaunchID: owner.LaunchID, Controller: owner.Controller})
	}
	return r
}

func ticketStoppedAgent(r domain.TrackerIntakeRecoveryReservation, owner domain.TrackerIntakeOwner) domain.TrackerIntakeRecoveryReservation {
	if !owner.Unknown && owner.Controller == "" && !r.HasStoppedAgent(owner.HandleID, owner.LaunchID, "") {
		r.StoppedAgents = append(append([]domain.TrackerIntakeStoppedOwner(nil), r.StoppedAgents...), domain.TrackerIntakeStoppedOwner{HandleID: owner.HandleID, LaunchID: owner.LaunchID})
	}
	return r
}

func (m *Manager) ticketRuntimeProof(ctx context.Context, o domain.TrackerIntakeOwnership, owner domain.TrackerIntakeOwner) (bool, bool) {
	if m.runtime == nil || owner.Unknown || owner.Controller != "" {
		return false, false
	}
	probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: owner.HandleID}, SessionID: o.SessionID, Generation: owner.LaunchID})
	if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited && probe.Reason != ports.FencedReasonBackendAbsent) {
		return false, false
	}
	alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: owner.HandleID})
	absent := err == nil && !alive
	publishedExit := o.Session != nil && o.IsCurrent(owner) && o.Session.Metadata.RuntimeHandleID == owner.HandleID && o.Session.Metadata.RuntimeLaunchID == owner.LaunchID && o.Session.Activity.State == domain.ActivityExited
	return absent || probe.Reason == ports.FencedReasonExactExited || publishedExit, absent
}

func (m *Manager) ticketRuntimeAbsent(ctx context.Context, id domain.SessionID, owner domain.TrackerIntakeOwner) bool {
	_, absent := m.ticketRuntimeProof(ctx, domain.TrackerIntakeOwnership{SessionID: id}, owner)
	return absent
}

func (m *Manager) upgradeTicketOwnerProofs(ctx context.Context, id domain.SessionID) error {
	o, found, err := m.store.GetTrackerIntakeOwnership(ctx, id)
	if err != nil || !found {
		return err
	}
	if !ticketLegacyStopHint(o) {
		return nil
	}
	proof := o.Recovery
	for _, owner := range o.Owners() {
		if !owner.Released {
			dead, absent := m.ticketRuntimeProof(ctx, o, owner)
			if absent {
				proof = ticketCompletedOwner(proof, owner)
			} else if dead {
				proof = ticketStoppedAgent(proof, owner)
			}
		}
	}
	next := o
	next.Recovery = proof
	if o.Recovery.StopProofPending || o.Recovery.CapacityReleased && next.HoldsCapacity() {
		proof.StopProofPending = next.HoldsCapacity()
	}
	if reflect.DeepEqual(proof.CompletedOwners, o.Recovery.CompletedOwners) && reflect.DeepEqual(proof.StoppedAgents, o.Recovery.StoppedAgents) && proof.StopProofPending == o.Recovery.StopProofPending && (!o.Recovery.CapacityReleased || !o.HoldsCapacity()) {
		return nil
	}
	return m.store.RecordTrackerIntakeOwnerProofs(ctx, o, proof)
}

func (m *Manager) recordTicketStoppedRuntime(ctx context.Context, id domain.SessionID, handle, launch string) error {
	o, found, err := m.store.GetTrackerIntakeOwnership(ctx, id)
	if err != nil || !found {
		return err
	}
	for _, owner := range o.Owners() {
		if !owner.Unknown && owner.Controller == "" && owner.HandleID == strings.TrimSpace(handle) && owner.LaunchID == strings.TrimSpace(launch) {
			return m.store.RecordTrackerIntakeOwnerProofs(ctx, o, ticketCompletedOwner(o.Recovery, owner))
		}
	}
	return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
}

func (m *Manager) ticketCapacityProof(ctx context.Context, o domain.TrackerIntakeOwnership) (domain.TrackerIntakeRecoveryReservation, error) {
	proof := o.Recovery
	for _, owner := range o.Owners() {
		if owner.Released || owner.Stopped {
			continue
		}
		if owner.Unknown {
			return proof, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		if owner.Controller != "" {
			return proof, errors.WithStack(ports.ErrChatRecoveryInconclusive)
		}
		dead, absent := m.ticketRuntimeProof(ctx, o, owner)
		if !dead {
			return proof, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		if absent {
			proof = ticketCompletedOwner(proof, owner)
		} else {
			proof = ticketStoppedAgent(proof, owner)
		}
	}
	proof.ReleasedRuntimeLaunchID = ""
	proof.ReleasedRuntimeHandleIDs = nil
	proof.ReleasedControllerGeneration = ""
	if o.Session != nil {
		row := o.Session.Metadata
		if proof.HasStoppedAgent(row.RuntimeHandleID, row.RuntimeLaunchID, "") {
			proof.ReleasedRuntimeLaunchID = row.RuntimeLaunchID
			proof.ReleasedRuntimeHandleIDs = []string{row.RuntimeHandleID}
		}
		if proof.HasStoppedOwner("", "", row.ControllerGeneration) {
			proof.ReleasedControllerGeneration = row.ControllerGeneration
		}
	}
	proof.CapacityReleased = true
	return proof, nil
}

func (m *Manager) recordTicketStoppedController(ctx context.Context, rec domain.SessionRecord) error {
	o, found, err := m.store.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil || !found {
		return err
	}
	if !o.Pending && o.Recovery.Failed == "" {
		return nil
	}
	generation := strings.TrimSpace(rec.Metadata.ControllerGeneration)
	if generation == "" || o.Session == nil || o.Session.Metadata.ControllerGeneration != generation || o.Session.ProjectID != rec.ProjectID || o.Session.IssueID != rec.IssueID {
		return errors.WithStack(ports.ErrChatRecoveryInconclusive)
	}
	owner := domain.TrackerIntakeOwner{Controller: generation}
	proof := ticketCompletedOwner(o.Recovery, owner)
	proof.ReleasedControllerGeneration = generation
	return m.store.RecordTrackerIntakeOwnerProofs(ctx, o, proof)
}

func ticketLegacyStopHint(o domain.TrackerIntakeOwnership) bool {
	r := o.Recovery
	return r.StopProofPending || r.CapacityReleased || r.ReleasedRuntimeLaunchID != "" || len(r.ReleasedRuntimeHandleIDs) > 0 || r.ReleasedControllerGeneration != "" || r.RuntimeTeardownCompletedLaunchID != "" || len(r.RuntimeTeardownCompletedHandleIDs) > 0 || (o.Session != nil && o.Session.RuntimeReleased())
}

// SessionAgentExited records capacity proof for an interrupted ticket's stopped agents.
func (m *Manager) SessionAgentExited(ctx context.Context, rec domain.SessionRecord) error {
	if rec.IssueID == "" || m.SessionMutationInProgress(rec.ID) {
		return nil
	}
	if err := m.beginAgentOperation(ctx, rec.ID, agentOperationReconcile); err != nil {
		if errors.Is(err, errAgentOperationInProgress) {
			return nil
		}
		return err
	}
	defer m.endAgentOperation(rec.ID, agentOperationReconcile)
	o, found, err := m.store.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil || !found {
		return err
	}
	if (!o.Pending && o.Recovery.Failed == "") || o.Session == nil || o.Session.IsTerminated ||
		o.Session.ProjectID != rec.ProjectID || o.Session.IssueID != rec.IssueID || o.Session.Harness != rec.Harness ||
		o.Session.Mode != rec.Mode || o.Session.Metadata.RuntimeHandleID != rec.Metadata.RuntimeHandleID ||
		o.Session.Metadata.RuntimeLaunchID != rec.Metadata.RuntimeLaunchID || o.Session.Metadata.ControllerGeneration != rec.Metadata.ControllerGeneration ||
		o.Session.Activity.State != domain.ActivityExited {
		return nil
	}
	proof, err := m.ticketExitCapacityProof(ctx, o)
	if errors.Is(err, ports.ErrRuntimeProbeInconclusive) {
		return nil
	}
	if err != nil {
		return err
	}
	if reflect.DeepEqual(o.Recovery, o.WithOwnerProof(proof).Recovery) {
		return nil
	}
	if err := m.store.RecordTrackerIntakeOwnerProofs(ctx, o, proof); err != nil {
		return err
	}
	current, found, err := m.store.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		return err
	}
	if !found || !ticketOwnershipProofMatches(o, proof, current) || current.HoldsCapacity() {
		return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	return nil
}

func (m *Manager) ticketExitCapacityProof(ctx context.Context, o domain.TrackerIntakeOwnership) (domain.TrackerIntakeRecoveryReservation, error) {
	proof := o.Recovery
	for _, owner := range o.Owners() {
		if owner.Released || owner.Stopped {
			continue
		}
		dead, absent := m.ticketRuntimeProof(ctx, domain.TrackerIntakeOwnership{SessionID: o.SessionID}, owner)
		if !dead {
			return proof, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
		}
		if absent {
			proof = ticketCompletedOwner(proof, owner)
		} else {
			proof = ticketStoppedAgent(proof, owner)
		}
	}
	return proof, nil
}
