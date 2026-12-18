package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

var errTrackerIntakeStartupListUnavailable = errors.New("startup tracker intake claim list unavailable")

// PrepareTrackerIntake settles interrupted starts once before ticket dispatch.
func (m *Manager) PrepareTrackerIntake(ctx context.Context) error {
	m.startupTrackerIntakeMu.Lock()
	defer m.startupTrackerIntakeMu.Unlock()
	if m.startupTrackerIntakeCutoff.IsZero() {
		m.startupTrackerIntakeCutoff = m.clock()
	}
	if !m.startupTrackerIntakeLoaded {
		claims, err := m.store.ListPendingTrackerIntakeClaims(ctx)
		if err != nil {
			m.startupTrackerIntakeListFailed = true
			return errors.Errorf("%w: %w", errTrackerIntakeStartupListUnavailable, err)
		}
		failed, err := m.store.ListFailedTrackerIntakeClaims(ctx)
		if err != nil {
			m.startupTrackerIntakeListFailed = true
			return errors.Errorf("%w: %w", errTrackerIntakeStartupListUnavailable, err)
		}
		claims = append(claims, failed...)
		m.startupTrackerIntakeListFailed = false
		for _, claim := range claims {
			if !claim.RecordedAt.After(m.startupTrackerIntakeCutoff) {
				m.startupTrackerIntakeClaims = append(m.startupTrackerIntakeClaims, claim)
			}
		}
		m.startupTrackerIntakeLoaded = true
	}
	m.startupTrackerIntakeClaims = append(m.startupTrackerIntakeClaims, m.startupTrackerIntakeProofRetries...)
	m.startupTrackerIntakeProofRetries = nil
	for len(m.startupTrackerIntakeClaims) > 0 {
		claim := m.startupTrackerIntakeClaims[0]
		if err := m.store.FailTrackerIntakeSession(ctx, claim.SessionID, m.clock()); err != nil {
			return err
		}
		if err := m.upgradeTicketOwnerProofs(ctx, claim.SessionID); err != nil {
			return err
		}
		owner, found, err := m.store.GetTrackerIntakeOwnership(ctx, claim.SessionID)
		if err != nil {
			return err
		}
		if found && owner.Recovery.StopProofPending {
			m.startupTrackerIntakeProofRetries = append(m.startupTrackerIntakeProofRetries, claim)
		}
		m.clearTrackerIntakeReaperFence(claim.SessionID)
		m.startupTrackerIntakeClaims = m.startupTrackerIntakeClaims[1:]
	}
	return nil
}
