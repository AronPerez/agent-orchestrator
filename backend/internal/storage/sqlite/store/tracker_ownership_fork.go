package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// FailTrackerIntakeSession settles an interrupted start without discarding its reservation.
func (s *Store) FailTrackerIntakeSession(ctx context.Context, id domain.SessionID, at time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.qw.FailPendingTrackerIntakeSession(ctx, gen.FailPendingTrackerIntakeSessionParams{SessionID: string(id), RecordedAt: at})
}

// GetTrackerIntakeOwnership reads the claim and its current session row.
func (s *Store) GetTrackerIntakeOwnership(ctx context.Context, id domain.SessionID) (domain.TrackerIntakeOwnership, bool, error) {
	claim, err := s.qr.GetTrackerIntakeOwnershipClaim(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TrackerIntakeOwnership{}, false, nil
	}
	if err != nil {
		return domain.TrackerIntakeOwnership{}, false, err
	}
	o := domain.TrackerIntakeOwnership{ProjectID: domain.ProjectID(claim.ProjectID), IssueID: domain.IssueID(claim.IssueID), SessionID: id, Pending: claim.State == "pending", RecoveryState: claim.RecoveryState}
	if err := json.Unmarshal([]byte(claim.RecoveryState), &o.Recovery); err != nil {
		return o, false, err
	}
	rec, found, err := s.GetSession(ctx, id)
	if err != nil {
		return o, false, err
	}
	if found {
		o.Session = &rec
	}
	return o, true, nil
}

func trackerIntakeCapacity(ctx context.Context, q *gen.Queries, project domain.ProjectID) (int, error) {
	rows, err := q.ListSessionsByProject(ctx, optionalProjectID(project))
	if err != nil {
		return 0, err
	}
	sessions := make([]domain.SessionRecord, 0, len(rows))
	for _, row := range rows {
		sessions = append(sessions, rowToRecord(gen.GetSessionRow(row)))
	}
	claims, err := q.ListTrackerIntakeClaims(ctx, string(project))
	if err != nil {
		return 0, err
	}
	var pending []domain.TrackerIntakePendingClaim
	var handled []domain.TrackerIntakeHandledRecord
	for _, claim := range claims {
		var r domain.TrackerIntakeRecoveryReservation
		if err := json.Unmarshal([]byte(claim.RecoveryState), &r); err != nil {
			return 0, err
		}
		if claim.State == "pending" {
			pending = append(pending, domain.TrackerIntakePendingClaim{ProjectID: project, IssueID: domain.IssueID(claim.IssueID), SessionID: domain.SessionID(claim.SessionID), Recovery: r})
		} else {
			handled = append(handled, domain.TrackerIntakeHandledRecord{ProjectID: project, IssueID: domain.IssueID(claim.IssueID), SessionID: domain.SessionID(claim.SessionID), Recovery: r})
		}
	}
	_, count := domain.TrackerIntakeCapacity(sessions, pending, handled, project)
	return count, nil
}

// GetFailedTrackerIntakeRecovery reads a retained failed reservation.
func (s *Store) GetFailedTrackerIntakeRecovery(ctx context.Context, id domain.SessionID) (domain.TrackerIntakeRecoveryReservation, bool, error) {
	o, found, err := s.GetTrackerIntakeOwnership(ctx, id)
	return o.Recovery, found && !o.Pending && o.Recovery.Failed != "", err
}

// RecordFailedTrackerIntakeRelease persists proof only for the unchanged failed claim.
func (s *Store) RecordFailedTrackerIntakeRelease(ctx context.Context, owner domain.TrackerIntakeOwnership, proof domain.TrackerIntakeRecoveryReservation) error {
	if owner.Pending || owner.Recovery.Failed == "" {
		return errors.New("ticket owner is not a failed claim")
	}
	return s.RecordTrackerIntakeOwnerProofs(ctx, owner, proof)
}

// ListFailedTrackerIntakeClaims lists retained starts for one startup snapshot.
func (s *Store) ListFailedTrackerIntakeClaims(ctx context.Context) ([]domain.TrackerIntakePendingClaim, error) {
	rows, err := s.qr.ListFailedTrackerIntakeClaims(ctx)
	if err != nil {
		return nil, err
	}
	claims := make([]domain.TrackerIntakePendingClaim, 0, len(rows))
	for _, row := range rows {
		claims = append(claims, domain.TrackerIntakePendingClaim{ProjectID: domain.ProjectID(row.ProjectID), IssueID: domain.IssueID(row.IssueID), SessionID: domain.SessionID(row.SessionID), RecordedAt: row.RecordedAt})
	}
	return claims, nil
}

// RecordTrackerIntakeOwnerProofs checkpoints exact completed owners without replacing unknown facts.
func (s *Store) RecordTrackerIntakeOwnerProofs(ctx context.Context, owner domain.TrackerIntakeOwnership, proof domain.TrackerIntakeRecoveryReservation) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	rec, found, err := s.GetSession(ctx, owner.SessionID)
	if err != nil {
		return err
	}
	if (owner.Session != nil) != found || (found && !reflect.DeepEqual(*owner.Session, rec)) {
		return errors.New("ticket session changed before completion proof")
	}
	state := "handled"
	if owner.Pending {
		state = "pending"
	}
	patch := owner.OwnerProofPatch(proof)
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	rows, err := s.qw.RecordTrackerIntakeOwnerProofs(ctx, gen.RecordTrackerIntakeOwnerProofsParams{SessionID: string(owner.SessionID), ExpectedState: state, ExpectedRecovery: owner.RecoveryState, ProofPatch: string(data)})
	if err != nil {
		return err
	}
	if rows != 1 {
		return errors.New("ticket owner changed before completion proof")
	}
	return nil
}
