package sessionmanager

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A slow or unavailable provider must not leave the board loading forever.
// This is a verification deadline, not an artificial delay before publication.
const statusVerificationLimit = 30 * time.Second

type statusRecovery struct {
	pending      bool
	failed       *domain.SessionRecord
	reaperFenced bool
}

// StatusRecoveryRevision fences API snapshots read concurrently with recovery.
func (m *Manager) StatusRecoveryRevision() uint64 {
	m.statusRecoveryMu.RLock()
	defer m.statusRecoveryMu.RUnlock()
	return m.statusRecoveryRevision
}

// SessionStatusReadiness describes this daemon's recovery observation. It is
// deliberately not durable: a new daemon must verify the sessions again.
func (m *Manager) SessionStatusReadiness(rec domain.SessionRecord) string {
	if rec.NeedsImportResume() {
		return "ready"
	}
	m.statusRecoveryMu.RLock()
	defer m.statusRecoveryMu.RUnlock()
	result, found := m.statusRecoveries[rec.ID]
	if found {
		// A deadline cancels the recovery context, but the dependency must return
		// before another attempt can safely own this session. Keep the UI checking
		// until the operation gate has actually been released.
		if result.pending {
			return "checking"
		}
		if result.failed != nil && !rec.IsTerminated && rec.Activity.State != domain.ActivityExited &&
			rec.ControllerOwner() == result.failed.ControllerOwner() && rec.Activity == result.failed.Activity {
			return "unavailable"
		}
		return "ready"
	}
	return m.startupStatusReadinessLocked()
}

func (m *Manager) startupStatusReadinessLocked() string {
	select {
	case <-m.startupBackgroundReconcileDone:
		if m.statusRecoveryFailed {
			return "unavailable"
		}
		return "ready"
	default:
	}
	return "checking"
}

// ChatControllerStopped reports a chat with no live controller and no check of its
// agent under way, so nobody can answer it. It does not prove the agent is gone.
func (m *Manager) ChatControllerStopped(id domain.SessionID) bool {
	if m.chat == nil {
		return false
	}
	m.statusRecoveryMu.RLock()
	result, found := m.statusRecoveries[id]
	checking := result.pending
	if !found {
		checking = m.startupStatusReadinessLocked() == "checking"
	}
	m.statusRecoveryMu.RUnlock()
	return !checking && !m.chat.HasLiveChatController(id)
}

// statusRecoveryPending reports a check of the session's agent still under
// way, such as a startup chat reattach retrying in the background: until it
// settles, the record still says what the agent was doing before the launch.
func (m *Manager) statusRecoveryPending(id domain.SessionID) bool {
	m.statusRecoveryMu.RLock()
	defer m.statusRecoveryMu.RUnlock()
	return m.statusRecoveries[id].pending
}

func (m *Manager) beginStatusRecovery(id domain.SessionID) {
	m.statusRecoveryMu.Lock()
	defer m.statusRecoveryMu.Unlock()
	result := m.statusRecoveries[id]
	result.pending = true
	result.failed = nil
	m.statusRecoveries[id] = result
	m.statusRecoveryRevision++
}

func (m *Manager) fenceStatusRecoveryFromReaper(id domain.SessionID) {
	m.statusRecoveryMu.Lock()
	defer m.statusRecoveryMu.Unlock()
	result := m.statusRecoveries[id]
	result.reaperFenced = true
	m.statusRecoveries[id] = result
	m.statusRecoveryRevision++
}

func (m *Manager) statusRecoveryReaperFenceActive(id domain.SessionID) bool {
	m.statusRecoveryMu.RLock()
	defer m.statusRecoveryMu.RUnlock()
	return m.statusRecoveries[id].reaperFenced
}

// markFreshSessionStatusReady keeps a session created by this daemon outside
// the startup snapshot's failure state. A concurrent startup recovery remains
// authoritative once it has already claimed the same session.
func (m *Manager) markFreshSessionStatusReady(id domain.SessionID) {
	m.statusRecoveryMu.Lock()
	defer m.statusRecoveryMu.Unlock()
	select {
	case <-m.startupBackgroundReconcileDone:
		// After a successful startup, an untracked session already reads as ready.
		// A deliberate relaunch still retires an earlier conservative reaper fence.
		if result, found := m.statusRecoveries[id]; !m.statusRecoveryFailed &&
			(!found || !result.reaperFenced) {
			return
		}
	default:
	}
	if result, found := m.statusRecoveries[id]; found && result.pending {
		return
	}
	m.statusRecoveries[id] = statusRecovery{}
	m.statusRecoveryRevision++
}

func (m *Manager) finishStatusRecovery(ctx context.Context, before domain.SessionRecord, recoveryErr error) {
	result := statusRecovery{}
	if recoveryErr != nil {
		current, found, err := m.store.GetSession(ctx, before.ID)
		if err == nil && found {
			before = current
		}
		result.failed = &before
	}
	m.statusRecoveryMu.Lock()
	if recoveryErr != nil {
		result.reaperFenced = m.statusRecoveries[before.ID].reaperFenced
	}
	m.statusRecoveries[before.ID] = result
	m.statusRecoveryRevision++
	m.statusRecoveryMu.Unlock()
}
