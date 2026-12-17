package sessionmanager

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (f *fakeStore) FailTrackerIntakeSession(ctx context.Context, id domain.SessionID, at time.Time) error {
	f.trackerIntakeMu.RLock()
	prior := f.trackerIntakeRecovery[id]
	pending := false
	for _, owner := range f.trackerIntakePending {
		if owner == id {
			pending = true
		}
	}
	f.trackerIntakeMu.RUnlock()
	if !pending {
		return nil
	}
	if err := f.CommitTrackerIntakeSession(ctx, id, at); err != nil {
		return err
	}
	prior.Failed = "Ticket session start did not finish. Start this ticket again manually."
	f.trackerIntakeMu.Lock()
	f.trackerIntakeRecovery[id] = prior
	f.trackerIntakeMu.Unlock()
	return nil
}

func (f *fakeStore) GetFailedTrackerIntakeRecovery(_ context.Context, id domain.SessionID) (domain.TrackerIntakeRecoveryReservation, bool, error) {
	f.trackerIntakeMu.RLock()
	defer f.trackerIntakeMu.RUnlock()
	owner, found := f.trackerIntakeRecovery[id]
	return owner, found && owner.Failed != "", nil
}
