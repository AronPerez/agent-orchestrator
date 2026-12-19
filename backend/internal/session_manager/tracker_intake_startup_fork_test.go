package sessionmanager

import (
	"context"
	"strings"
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

func (f *fakeStore) GetTrackerIntakeOwnership(ctx context.Context, id domain.SessionID) (domain.TrackerIntakeOwnership, bool, error) {
	r, pending, err := f.GetPendingTrackerIntakeRecovery(ctx, id)
	if err != nil {
		return domain.TrackerIntakeOwnership{}, false, err
	}
	if !pending {
		var failed bool
		r, failed, err = f.GetFailedTrackerIntakeRecovery(ctx, id)
		if err != nil || !failed {
			return domain.TrackerIntakeOwnership{}, false, err
		}
	}
	rec, found, err := f.GetSession(ctx, id)
	if err != nil {
		return domain.TrackerIntakeOwnership{}, false, err
	}
	o := domain.TrackerIntakeOwnership{SessionID: id, Pending: pending, Recovery: r, ProjectID: rec.ProjectID, IssueID: rec.IssueID}
	if found {
		o.Session = &rec
	}
	return o, true, nil
}

func (f *fakeStore) ListTrackerIntakeHandled(_ context.Context, project domain.ProjectID) ([]domain.TrackerIntakeHandledRecord, error) {
	f.trackerIntakeMu.RLock()
	defer f.trackerIntakeMu.RUnlock()
	var out []domain.TrackerIntakeHandledRecord
	for key, id := range f.trackerIntakeHandled {
		prefix, issue, ok := strings.Cut(key, "\x00")
		if ok && domain.ProjectID(prefix) == project {
			out = append(out, domain.TrackerIntakeHandledRecord{ProjectID: project, IssueID: domain.IssueID(issue), SessionID: id, Recovery: f.trackerIntakeRecovery[id]})
		}
	}
	return out, nil
}

func (f *fakeStore) RecordFailedTrackerIntakeRelease(_ context.Context, owner domain.TrackerIntakeOwnership, proof domain.TrackerIntakeRecoveryReservation) error {
	f.trackerIntakeMu.Lock()
	defer f.trackerIntakeMu.Unlock()
	f.trackerIntakeRecovery[owner.SessionID] = proof
	return nil
}

func (f *fakeStore) ListFailedTrackerIntakeClaims(ctx context.Context) ([]domain.TrackerIntakePendingClaim, error) {
	f.trackerIntakeMu.RLock()
	defer f.trackerIntakeMu.RUnlock()
	var claims []domain.TrackerIntakePendingClaim
	for key, id := range f.trackerIntakeHandled {
		project, issue, ok := strings.Cut(key, "\x00")
		if ok && f.trackerIntakeRecovery[id].Failed != "" {
			claims = append(claims, domain.TrackerIntakePendingClaim{ProjectID: domain.ProjectID(project), IssueID: domain.IssueID(issue), SessionID: id})
		}
	}
	return claims, nil
}
func (f *fakeStore) RecordTrackerIntakeOwnerProofs(_ context.Context, owner domain.TrackerIntakeOwnership, proof domain.TrackerIntakeRecoveryReservation) error {
	f.trackerIntakeMu.Lock()
	defer f.trackerIntakeMu.Unlock()
	f.trackerIntakeRecovery[owner.SessionID] = owner.WithOwnerProof(proof).Recovery
	return nil
}
