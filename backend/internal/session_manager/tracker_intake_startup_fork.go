package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

var errTrackerIntakeStartupListUnavailable = errors.New("startup tracker intake claim list unavailable")

// PrepareTrackerIntake settles startup claims before intake dispatch.
func (m *Manager) PrepareTrackerIntake(ctx context.Context) error {
	return m.failStartupTrackerIntakeClaims(ctx)
}

func (m *Manager) failStartupTrackerIntakeClaims(ctx context.Context) error {
	m.startupTrackerIntakeMu.Lock()
	defer m.startupTrackerIntakeMu.Unlock()
	if !m.startupTrackerIntakeLoaded {
		claims, err := m.store.ListPendingTrackerIntakeClaims(ctx)
		if err != nil {
			m.startupTrackerIntakeListFailed = true
			return errors.Errorf("%w: %w", errTrackerIntakeStartupListUnavailable, err)
		}
		m.startupTrackerIntakeListFailed = false
		m.startupTrackerIntakeClaims = claims
		m.startupTrackerIntakeOwners = make(map[domain.SessionID]domain.TrackerIntakeRecoveryReservation, len(claims))
		for _, claim := range claims {
			m.startupTrackerIntakeOwners[claim.SessionID] = claim.Recovery
		}
		m.startupTrackerIntakeLoaded = true
	}
	for _, claim := range m.startupTrackerIntakeClaims {
		if err := m.store.FailTrackerIntakeSession(ctx, claim.SessionID, m.clock()); err != nil {
			return err
		}
		m.clearTrackerIntakeReaperFence(claim.SessionID)
	}
	m.startupTrackerIntakeClaims = nil
	return nil
}
