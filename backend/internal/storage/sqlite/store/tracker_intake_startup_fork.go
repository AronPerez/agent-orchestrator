package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// FailTrackerIntakeSession marks an interrupted pending start as a handled failure.
func (s *Store) FailTrackerIntakeSession(ctx context.Context, id domain.SessionID, failedAt time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.FailPendingTrackerIntakeSession(ctx, gen.FailPendingTrackerIntakeSessionParams{RecordedAt: failedAt, SessionID: string(id)}); err != nil {
		return errors.Errorf("fail interrupted tracker intake session %s: %w", id, err)
	}
	return nil
}

// GetFailedTrackerIntakeRecovery returns the preserved ownership of a failed start.
func (s *Store) GetFailedTrackerIntakeRecovery(ctx context.Context, id domain.SessionID) (domain.TrackerIntakeRecoveryReservation, bool, error) {
	raw, err := s.qr.GetFailedTrackerIntakeRecovery(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TrackerIntakeRecoveryReservation{}, false, nil
	}
	if err != nil {
		return domain.TrackerIntakeRecoveryReservation{}, false, errors.Errorf("read failed tracker intake owner %s: %w", id, err)
	}
	var owner domain.TrackerIntakeRecoveryReservation
	if err := json.Unmarshal([]byte(raw), &owner); err != nil {
		return owner, false, errors.Errorf("decode failed tracker intake owner %s: %w", id, err)
	}
	return owner, true, nil
}
