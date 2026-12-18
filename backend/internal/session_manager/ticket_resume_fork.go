package sessionmanager

import (
	"context"
	"reflect"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type ticketResumeKey struct{}
type ticketResumePermit struct {
	id     domain.SessionID
	source *domain.TrackerIntakeOwnership
}

func ticketExplicitResume(ctx context.Context, id domain.SessionID) context.Context {
	return context.WithValue(ctx, ticketResumeKey{}, &ticketResumePermit{id: id})
}

func (m *Manager) ticketInPlaceRestarter(handle ports.RuntimeHandle) (ports.RuntimeRestarter, error) {
	restarter, ok := m.runtime.(ports.RuntimeRestarter)
	if !ok {
		return nil, errors.New("pending ticket Resume requires an in-place runtime restarter; terminal host preserved")
	}
	if policy, ok := m.runtime.(interface {
		CanRestartInPlace(ports.RuntimeHandle) bool
	}); ok && !policy.CanRestartInPlace(handle) {
		return nil, errors.New("pending ticket Resume cannot replace this terminal host; terminal host preserved")
	}
	return restarter, nil
}

func (m *Manager) checkTicketInPlaceResume(ctx context.Context, o domain.TrackerIntakeOwnership) (bool, error) {
	permit, _ := ctx.Value(ticketResumeKey{}).(*ticketResumePermit)
	if permit == nil || permit.id != o.SessionID || !o.Pending || o.Recovery.Failed != "" || o.Recovery.WorkspaceCreationIntent || o.Session == nil || o.Session.IsTerminated || o.Session.RuntimeReleased() || o.Session.Activity.State != domain.ActivityExited || domain.NormalizeSessionMode(o.Session.Mode) != domain.SessionModeTUI || !o.WorkspaceMatches() {
		return false, nil
	}
	owners := o.Owners()
	if len(owners) != 1 || owners[0].Unknown || owners[0].Released || owners[0].Controller != "" || !o.IsCurrent(owners[0]) {
		return false, nil
	}
	owner := owners[0]
	row := o.Session.Metadata
	if row.RuntimeHandleID != owner.HandleID || row.RuntimeLaunchID != owner.LaunchID {
		return false, nil
	}
	if _, err := m.ticketInPlaceRestarter(ports.RuntimeHandle{ID: owner.HandleID}); err != nil {
		return true, err
	}
	if err := m.ticketResumeSourceProbe(ctx, o); err != nil {
		return true, err
	}
	current, found, err := m.store.GetTrackerIntakeOwnership(ctx, o.SessionID)
	if err != nil {
		return true, err
	}
	if !found || !reflect.DeepEqual(current, o) {
		return true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	if permit.source != nil && !reflect.DeepEqual(*permit.source, o) {
		return true, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	permit.source = &o
	return true, nil
}

func (m *Manager) ticketResumeSourceProbe(ctx context.Context, o domain.TrackerIntakeOwnership) error {
	row := o.Session.Metadata
	probe := m.runtime.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: row.RuntimeHandleID}, SessionID: o.SessionID, Generation: row.RuntimeLaunchID, NativeIdentity: row.AgentSessionID})
	if probe.Liveness != ports.FencedDead || (probe.Reason != ports.FencedReasonExactAbsent && probe.Reason != ports.FencedReasonExactExited) {
		return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	alive, err := m.runtime.IsAlive(ctx, ports.RuntimeHandle{ID: row.RuntimeHandleID})
	if err != nil || !alive {
		return errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	return nil
}

func (m *Manager) restartTicketInPlace(ctx context.Context, source domain.TrackerIntakeOwnership, reserved domain.TrackerIntakeRecoveryReservation, cfg ports.RuntimeConfig) (ports.RuntimeHandle, error) {
	handle := ports.RuntimeHandle{ID: source.Session.Metadata.RuntimeHandleID}
	restarter, err := m.ticketInPlaceRestarter(handle)
	if err != nil {
		return ports.RuntimeHandle{}, err
	}
	before, found, err := m.store.GetTrackerIntakeOwnership(ctx, source.SessionID)
	if err != nil {
		return ports.RuntimeHandle{}, err
	}
	if !found || !before.Pending || !reflect.DeepEqual(before.Recovery, reserved) || before.Session == nil || !reflect.DeepEqual(before.Session, source.Session) {
		return ports.RuntimeHandle{}, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	if err := m.ticketResumeSourceProbe(ctx, source); err != nil {
		return ports.RuntimeHandle{}, err
	}
	after, found, err := m.store.GetTrackerIntakeOwnership(ctx, source.SessionID)
	if err != nil {
		return ports.RuntimeHandle{}, err
	}
	if !found || !reflect.DeepEqual(before, after) {
		return ports.RuntimeHandle{}, errors.WithStack(ports.ErrRuntimeProbeInconclusive)
	}
	return restarter.Restart(ctx, handle, cfg)
}
