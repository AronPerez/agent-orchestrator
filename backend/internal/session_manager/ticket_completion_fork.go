package sessionmanager

import (
	"context"
	"reflect"
	"strings"
	"time"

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
	probe, absent := m.ticketRuntimeEvidence(ctx, o.SessionID, owner)
	if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited && probe.Reason != ports.FencedReasonBackendAbsent) {
		return false, false
	}
	publishedExit := o.Session != nil && o.IsCurrent(owner) && o.Session.Metadata.RuntimeHandleID == owner.HandleID && o.Session.Metadata.RuntimeLaunchID == owner.LaunchID && o.Session.Activity.State == domain.ActivityExited
	return absent || probe.Reason == ports.FencedReasonExactExited || publishedExit, absent
}

func (m *Manager) ticketRuntimeEvidence(ctx context.Context, id domain.SessionID, owner domain.TrackerIntakeOwner) (ports.FencedProbeResult, bool) {
	if m.runtime == nil || owner.Unknown || owner.Controller != "" {
		return ports.FencedProbeResult{}, false
	}
	probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: owner.HandleID}, SessionID: id, Generation: owner.LaunchID})
	if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited && probe.Reason != ports.FencedReasonBackendAbsent) {
		return probe, false
	}
	alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: owner.HandleID})
	return probe, err == nil && !alive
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

type ticketExitRetry struct {
	owner         domain.SessionRecord
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}
	next          time.Time
	attempts      int
	retain        bool
	reportedError bool
	recovery      domain.TrackerIntakeRecoveryReservation
	hasRecovery   bool
	proof         domain.TrackerIntakeRecoveryReservation
}

// SessionAgentExited records capacity proof for an interrupted ticket's stopped agents.
func (m *Manager) SessionAgentExited(ctx context.Context, rec domain.SessionRecord) error {
	if rec.IssueID == "" || m.backgroundContext.Err() != nil {
		return nil //nolint:nilerr // Lifecycle cancellation ends observation without failing the exit report.
	}
	m.ticketExitRetryMu.Lock()
	if prior := m.ticketExitRetries[rec.ID]; prior != nil {
		if prior.owner.Metadata.RuntimeHandleID == rec.Metadata.RuntimeHandleID && prior.owner.Metadata.RuntimeLaunchID == rec.Metadata.RuntimeLaunchID && prior.owner.Metadata.ControllerGeneration == rec.Metadata.ControllerGeneration {
			m.ticketExitRetryMu.Unlock()
			return nil
		}
		prior.cancel()
		if m.ticketExitWake != nil {
			select {
			case m.ticketExitWake <- struct{}{}:
			default:
			}
		}
	}
	workerCtx, cancel := context.WithCancel(m.backgroundContext)
	run := &ticketExitRetry{owner: rec, ctx: workerCtx, cancel: cancel, done: make(chan struct{})}
	if m.ticketExitRetries == nil {
		m.ticketExitRetries = make(map[domain.SessionID]*ticketExitRetry)
	}
	m.ticketExitRetries[rec.ID] = run
	m.ticketExitRetryMu.Unlock()
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	stopCancellation := context.AfterFunc(workerCtx, cancelAttempt)
	retry, err := m.observeTicketAgentExit(attemptCtx, rec, run)
	stopCancellation()
	cancelAttempt()
	if !retry || workerCtx.Err() != nil {
		m.finishTicketExitRetry(rec.ID, run)
		return err
	}
	m.scheduleTicketExitRetry(run)
	return err
}

func (m *Manager) finishTicketExitRetry(id domain.SessionID, run *ticketExitRetry) {
	run.cancel()
	m.ticketExitRetryMu.Lock()
	if m.ticketExitRetries[id] == run {
		delete(m.ticketExitRetries, id)
	}
	delete(m.ticketExitQueue, run)
	m.ticketExitRetryMu.Unlock()
	close(run.done)
}

func (m *Manager) scheduleTicketExitRetry(run *ticketExitRetry) {
	m.ticketExitRetryMu.Lock()
	run.next = time.Now().Add(100 * time.Millisecond)
	if m.ticketExitQueue == nil {
		m.ticketExitQueue = make(map[*ticketExitRetry]struct{})
	}
	m.ticketExitQueue[run] = struct{}{}
	if m.ticketExitWake == nil {
		m.ticketExitWake = make(chan struct{}, 1)
		go m.runTicketExitRetries(m.ticketExitWake)
	}
	select {
	case m.ticketExitWake <- struct{}{}:
	default:
	}
	m.ticketExitRetryMu.Unlock()
}

func (m *Manager) runTicketExitRetries(wake chan struct{}) {
	delays := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}
	for {
		m.ticketExitRetryMu.Lock()
		var run *ticketExitRetry
		for candidate := range m.ticketExitQueue {
			if !candidate.next.IsZero() && (run == nil || candidate.next.Before(run.next)) {
				run = candidate
			}
		}
		if run == nil {
			m.ticketExitWake = nil
			m.ticketExitRetryMu.Unlock()
			return
		}
		delay := time.Until(run.next)
		m.ticketExitRetryMu.Unlock()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-wake:
			case <-m.backgroundContext.Done():
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		if run.ctx.Err() != nil {
			m.finishTicketExitRetry(run.owner.ID, run)
			continue
		}
		if time.Now().Before(run.next) {
			continue
		}
		attemptCtx, cancel := context.WithTimeout(run.ctx, 2*time.Second)
		retry, err := m.observeTicketAgentExit(attemptCtx, run.owner, run)
		cancel()
		if err != nil && !run.reportedError && run.ctx.Err() == nil {
			m.logger.Warn("ticket exit observation failed", "error", err)
			run.reportedError = true
		}
		if !retry || run.ctx.Err() != nil {
			m.finishTicketExitRetry(run.owner.ID, run)
			continue
		}
		run.attempts++
		if run.attempts >= 6 && !run.retain {
			m.finishTicketExitRetry(run.owner.ID, run)
			continue
		}
		i := run.attempts - 1
		if i >= len(delays) {
			i = len(delays) - 1
		}
		m.ticketExitRetryMu.Lock()
		run.next = time.Now().Add(delays[i])
		m.ticketExitRetryMu.Unlock()
	}
}

func (m *Manager) observeTicketAgentExit(ctx context.Context, rec domain.SessionRecord, run *ticketExitRetry) (bool, error) {
	if m.SessionMutationInProgress(rec.ID) {
		run.retain = true
		return true, nil
	}
	if err := m.beginAgentOperation(ctx, rec.ID, agentOperationReconcile); err != nil {
		run.retain = true
		if errors.Is(err, errAgentOperationInProgress) {
			return true, nil
		}
		return true, err
	}
	defer m.endAgentOperation(rec.ID, agentOperationReconcile)
	o, found, err := m.store.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		run.retain = true
		return true, err
	}
	if !found {
		return false, nil
	}
	if (!o.Pending && o.Recovery.Failed == "") || o.Session == nil || o.Session.IsTerminated ||
		o.Session.ProjectID != rec.ProjectID || o.Session.IssueID != rec.IssueID || o.Session.Harness != rec.Harness ||
		o.Session.Mode != rec.Mode || o.Session.Metadata.RuntimeHandleID != rec.Metadata.RuntimeHandleID ||
		o.Session.Metadata.RuntimeLaunchID != rec.Metadata.RuntimeLaunchID || o.Session.Metadata.ControllerGeneration != rec.Metadata.ControllerGeneration ||
		o.Session.Activity.State != domain.ActivityExited {
		return false, nil
	}
	reservation := o.Recovery
	reservation.CompletedOwners = nil
	reservation.StoppedAgents = nil
	reservation.CapacityReleased = false
	reservation.StopProofPending = false
	if !run.hasRecovery || !reflect.DeepEqual(run.recovery, reservation) {
		run.proof = domain.TrackerIntakeRecoveryReservation{}
		run.recovery = reservation
		run.hasRecovery = true
	}
	observed := o
	owners := o.Owners()
	for _, owner := range run.proof.CompletedOwners {
		for _, current := range owners {
			if !current.Unknown && current.HandleID == owner.HandleID && current.LaunchID == owner.LaunchID && current.Controller == owner.Controller {
				observed.Recovery = ticketCompletedOwner(observed.Recovery, current)
				break
			}
		}
	}
	for _, owner := range run.proof.StoppedAgents {
		for _, current := range owners {
			if !current.Unknown && current.HandleID == owner.HandleID && current.LaunchID == owner.LaunchID && current.Controller == owner.Controller {
				observed.Recovery = ticketStoppedAgent(observed.Recovery, current)
				break
			}
		}
	}
	proof, err := m.ticketExitCapacityProof(ctx, observed)
	run.proof.CompletedOwners = proof.CompletedOwners
	run.proof.StoppedAgents = proof.StoppedAgents
	if len(proof.CompletedOwners) > len(o.Recovery.CompletedOwners) || len(proof.StoppedAgents) > len(o.Recovery.StoppedAgents) {
		run.retain = true
	}
	if errors.Is(err, ports.ErrRuntimeProbeInconclusive) {
		return true, nil
	}
	if err != nil {
		run.retain = true
		return true, err
	}
	if reflect.DeepEqual(o.Recovery, o.WithOwnerProof(proof).Recovery) {
		return false, nil
	}
	if err := m.store.RecordTrackerIntakeOwnerProofs(ctx, o, proof); err != nil {
		run.retain = true
		return true, err
	}
	current, found, err := m.store.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		run.retain = true
		return true, err
	}
	if !found || !ticketOwnershipProofMatches(o, proof, current) || current.HoldsCapacity() {
		return true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	return false, nil
}

func (m *Manager) ticketExitCapacityProof(ctx context.Context, o domain.TrackerIntakeOwnership) (domain.TrackerIntakeRecoveryReservation, error) {
	proof := o.Recovery
	inconclusive := false
	for _, owner := range o.Owners() {
		if owner.Released || owner.Stopped {
			continue
		}
		probe, absent := m.ticketRuntimeEvidence(ctx, o.SessionID, owner)
		reportedOwner := o.Session != nil && o.IsCurrent(owner) && owner.HandleID == o.Session.Metadata.RuntimeHandleID && owner.LaunchID == o.Session.Metadata.RuntimeLaunchID
		if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited && probe.Reason != ports.FencedReasonBackendAbsent) ||
			(!absent && probe.Reason != ports.FencedReasonExactExited && (probe.Reason != ports.FencedReasonExactAbsent || !reportedOwner)) {
			inconclusive = true
			continue
		}
		if absent {
			proof = ticketCompletedOwner(proof, owner)
		} else {
			proof = ticketStoppedAgent(proof, owner)
		}
	}
	if inconclusive {
		return proof, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	return proof, nil
}
