package sessionmanager

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// checkSessionHealth observes existing controllers. Startup must never create a
// provider, restore a worktree, or replay a task to discover whether it is alive.
func (m *Manager) checkSessionHealth(ctx context.Context, rec domain.SessionRecord) error {
	// An imported history has no workspace until it is opened; it is not an interrupted spawn.
	if rec.ProvisionState.WithDefault() != domain.SessionProvisionReady || rec.NeedsImportResume() {
		return nil
	}
	if rec.BorrowsWorkspace() {
		return m.checkSubagentHealth(ctx, rec)
	}
	project, err := m.loadSessionProject(ctx, rec)
	if err != nil {
		return err
	}
	if legacyInterruptedClientSetup(rec) {
		settled, current, err := m.rollbackLegacyClientSetup(ctx, rec)
		if err != nil || settled {
			return err
		}
		rec = current
	}
	owner, pending, err := m.store.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil {
		return errors.Errorf("check session %s: tracker intake claim: %w", rec.ID, err)
	}
	if pending {
		m.startupTrackerIntakeMu.Lock()
		listFailed := m.startupTrackerIntakeListFailed
		m.startupTrackerIntakeMu.Unlock()
		if listFailed {
			m.fenceStatusRecoveryFromReaper(rec.ID)
			return ports.ErrRuntimeProbeInconclusive
		}
		if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat {
			if owner.DeliveryPossible && !owner.CapacityReleased {
				return m.reconnectPendingTrackerIntakeChat(ctx, rec, project)
			}
			if !owner.DeliveryPossible && !owner.CapacityReleased && trackerIntakeChatReservationMatchesSession(rec, owner) {
				return m.reconnectReservedTrackerIntakeChat(ctx, rec, project, owner)
			}
			return nil
		}
		return m.checkPendingTrackerIntakeTerminal(ctx, rec, owner)
	}
	if _, _, err := m.checkTicketOwnership(ctx, rec.ID, ticketObserve); err != nil {
		return err
	}
	// Preserve cleanup of interrupted spawns that never committed a workspace.
	// Their client request IDs must remain retryable after a daemon crash.
	if rec.Metadata.WorkspacePath == "" ||
		(rec.Metadata.Branch == "" && projectKindForSession(project, rec.ProjectID) != domain.ProjectKindScratch) {
		if _, err := m.reapFailedTicketOwners(ctx, rec.ID); err != nil {
			m.fenceStatusRecoveryFromReaper(rec.ID)
		}
		m.rollbackSpawnSeedRow(ctx, rec.ID)
		return nil
	}
	if domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat {
		if m.chat == nil {
			return errors.WithStack(ports.ErrChatUnsupported)
		}
		if m.chat.HasLiveChatController(rec.ID) {
			return nil
		}
		if rec.Metadata.ProviderConversationID == "" {
			return errors.Errorf("check session %s: %w", rec.ID, ErrIncompleteHandle)
		}
		ws, err := m.workspaceFor(ctx, rec)
		if err != nil {
			return err
		}
		_, err = m.resumeChatController(ctx, "check session", rec, project,
			ws, false, true, "")
		if rec.Kind == domain.KindOrchestrator &&
			(errors.Is(err, ports.ErrChatLaunchChanged) || errors.Is(err, persistenthost.ErrIncompatible)) {
			return m.relaunchChangedOrchestrator(ctx, rec)
		}
		if rec.Kind == domain.KindSubagent && errors.Is(err, persistenthost.ErrIncompatible) {
			return m.stopIncompatibleSubagent(ctx, rec)
		}
		if errors.Is(err, ports.ErrCloudSandboxRemoved) {
			if err := persistenthost.Shutdown(ctx, m.dataDir, string(rec.ID)); err != nil {
				return errors.Errorf("stop session %s of the removed Cloud sandbox: %w", rec.ID, err)
			}
			return m.recordAgentExited(ctx, rec)
		}
		if errors.Is(err, ports.ErrChatHostNotRunning) || m.killedWithAgent(rec.ID, err) {
			return m.recordAgentLost(ctx, rec)
		}
		return err
	}
	return m.checkTerminalHealth(ctx, rec)
}

// relaunchChangedOrchestrator replaces an orchestrator whose provider was
// launched for a configuration AO no longer gives it (Orchestrator V2's fixed
// permissions and artifacts-only edits). Such a host can never be adopted, so
// rather than leave the orchestrator stopped until the user resumes it, the old
// host is stopped and the orchestrator starts again once this check ends.
func (m *Manager) relaunchChangedOrchestrator(ctx context.Context, rec domain.SessionRecord) error {
	if err := persistenthost.Shutdown(ctx, m.dataDir, string(rec.ID)); err != nil {
		return errors.Errorf("stop orchestrator %s launched with an old configuration: %w", rec.ID, err)
	}
	if err := m.recordAgentExited(ctx, rec); err != nil {
		return err
	}
	if m.backgroundContext == nil {
		// Nothing owns a background resume: the user resumes it.
		return nil
	}
	m.logger.Info("reconcile: relaunching orchestrator whose launch changed", "sessionID", rec.ID)
	go m.resumeAfterReconcile(m.backgroundContext, rec.ID)
	return nil
}

// resumeAfterReconcile resumes a session once the startup check that holds it
// lets go, giving up after a bounded wait.
func (m *Manager) resumeAfterReconcile(ctx context.Context, id domain.SessionID) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		_, err := m.ResumeAgentWithMode(ctx, id)
		if !errors.Is(err, ErrResumeInProgress) || time.Now().After(deadline) {
			if err != nil {
				m.logger.Warn("reconcile: orchestrator relaunch failed", "sessionID", id, "error", err)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// checkTerminalHealth observes a Terminal UI session's runtime at startup,
// for project and bot sessions alike: a live one is kept as it is, a gone one
// is recorded stopped and resumable.
func (m *Manager) checkTerminalHealth(ctx context.Context, rec domain.SessionRecord) error {
	if checked, err := m.checkStartupTrackerIntakeRuntime(ctx, rec); checked || err != nil {
		return err
	}
	handle := runtimeHandle(rec.Metadata)
	if handle.ID == "" {
		return m.recordTerminalStoppedAtStartup(ctx, rec)
	}
	alive, err := m.runtime.IsAlive(ctx, handle)
	if err != nil {
		return errors.Errorf("check session %s: %w", rec.ID, err)
	}
	if alive {
		// The start hook may fail without stopping the TUI. Keep a live runtime
		// intact; its unverified identity will not qualify for native restore.
		return nil
	}
	return m.recordTerminalStoppedAtStartup(ctx, rec)
}

func (m *Manager) reconnectReservedTrackerIntakeChat(
	ctx context.Context,
	rec domain.SessionRecord,
	project domain.ProjectRecord,
	reservation domain.TrackerIntakeRecoveryReservation,
) error {
	if m.chat == nil {
		return ports.ErrChatUnsupported
	}
	if rec.Metadata.ProviderConversationID == "" {
		return errors.Errorf("check session %s: reserved tracker intake chat has no provider conversation: %w", rec.ID, ErrIncompleteHandle)
	}
	if !m.chat.HasLiveChatController(rec.ID) {
		_, err := m.resumeChatController(ctx, "check reserved tracker intake", rec, project,
			workspaceInfo(rec), false, true, reservation.ControllerGeneration)
		if err != nil && !errors.Is(err, ports.ErrChatHostNotRunning) {
			return err
		}
		if err != nil {
			// ControllerReady durably published this exact generation before the
			// relaunch marker could be written. Preserve it as a resumable owner even
			// when the provider host has since stopped.
			if !reservation.RelaunchPublished {
				if publishErr := m.markTrackerIntakeRelaunchPublished(ctx, rec.ID); publishErr != nil {
					return errors.Errorf("check session %s: publish recovered tracker intake Chat: %w", rec.ID, publishErr)
				}
			}
			if recordErr := m.recordAgentExited(ctx, rec); recordErr != nil {
				return recordErr
			}
			if proofErr := m.recordTicketStoppedController(ctx, rec); proofErr != nil {
				return proofErr
			}
			if releaseErr := m.markTrackerIntakeCapacityReleasedAfterControllerStop(ctx, rec.ID); releaseErr != nil {
				return errors.Errorf("check session %s: release stopped published tracker intake chat: %w", rec.ID, releaseErr)
			}
			return nil
		}
	}
	if !reservation.RelaunchPublished {
		if err := m.markTrackerIntakeRelaunchPublished(ctx, rec.ID); err != nil {
			return errors.Errorf("check session %s: publish reattached tracker intake Chat: %w", rec.ID, err)
		}
	}
	return nil
}

func (m *Manager) reconnectPendingTrackerIntakeChat(ctx context.Context, rec domain.SessionRecord, project domain.ProjectRecord) error {
	if m.chat == nil {
		return ports.ErrChatUnsupported
	}
	if rec.Metadata.ProviderConversationID == "" {
		return errors.Errorf("check session %s: pending tracker intake chat has no provider conversation: %w", rec.ID, ErrIncompleteHandle)
	}
	if !m.chat.HasLiveChatController(rec.ID) {
		_, err := m.resumeChatController(ctx, "check pending tracker intake", rec, project,
			workspaceInfo(rec), false, true, "")
		if errors.Is(err, ports.ErrChatHostNotRunning) {
			return m.settleMissingTrackerIntakeChatHost(ctx, rec)
		}
		if err != nil {
			return err
		}
	}
	if err := m.store.CommitTrackerIntakeSession(ctx, rec.ID, m.clock()); err != nil {
		return errors.Errorf("check session %s: commit reattached tracker intake chat: %w", rec.ID, err)
	}
	return nil
}

func (m *Manager) settleMissingTrackerIntakeChatHost(ctx context.Context, rec domain.SessionRecord) error {
	if err := m.recordTicketStoppedController(ctx, rec); err != nil {
		return err
	}
	if err := m.recordAgentExited(ctx, rec); err != nil {
		return err
	}
	if err := m.store.CommitStoppedTrackerIntakeSession(ctx, rec.ID, m.clock()); err != nil {
		return errors.Errorf("check session %s: preserve missing tracker intake chat claim: %w", rec.ID, err)
	}
	return nil
}

// recordTerminalStoppedAtStartup keeps a terminal whose runtime ended while AO
// was down (a reboot, a crash, a quit that stopped its agents) stopped and
// resumable, like a Chat whose host is gone. Releasing the launch first stops
// the reaper from reading that death as a crash and archiving the session.
func (m *Manager) recordTerminalStoppedAtStartup(ctx context.Context, rec domain.SessionRecord) error {
	if err := m.releaseTerminalRuntime(ctx, rec); err != nil {
		return errors.Errorf("check session %s: %w", rec.ID, err)
	}
	return m.recordAgentExited(ctx, rec)
}

// defaultStartupHealthRetryDelays spaces retries for a transient startup
// classification failure. The retry only observes existing owners: it never
// launches a provider, restores a workspace, or replays a task.
var defaultStartupHealthRetryDelays = []time.Duration{
	2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second,
	30 * time.Second, time.Minute, time.Minute,
}

// retryableStartupChatCheck reports failures a later reattach can succeed past:
// the check's deadline (a busy writer at startup) and an inconclusive host owner
// (a replaced daemon has not detached yet). Anything else needs the user.
func retryableStartupChatCheck(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ports.ErrChatRecoveryInconclusive)
}

// retryStartupHealthChecks reclassifies sessions whose startup check failed
// transiently. Sessions stay fenced from the reaper until a successful check;
// a final failure remains unavailable and fail-closed.
func (m *Manager) retryStartupHealthChecks(ctx context.Context, ids []domain.SessionID) {
	for i, delay := range m.startupHealthRetryDelays {
		if len(ids) == 0 {
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		final := i == len(m.startupHealthRetryDelays)-1
		remaining := ids[:0]
		for _, id := range ids {
			if m.retryStartupHealthCheck(ctx, id, final) {
				remaining = append(remaining, id)
			}
		}
		ids = remaining
	}
}

// retryStartupHealthCheck makes one observation attempt and reports whether the
// session still needs another one. Every other outcome settles its readiness.
func (m *Manager) retryStartupHealthCheck(ctx context.Context, id domain.SessionID, final bool) bool {
	rec, found, err := m.store.GetSession(ctx, id)
	if err != nil {
		if !final && ctx.Err() == nil {
			return true
		}
		m.finishStatusRecovery(ctx, domain.SessionRecord{ID: id}, err)
		return false
	}
	if !found || rec.IsTerminated || rec.HibernatedAt != nil ||
		(domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat && m.chat != nil &&
			m.chat.HasLiveChatController(id) && !m.statusRecoveryReaperFenceActive(id)) {
		// Gone, asleep, or already reattached (for example by Resume).
		m.finishStatusRecovery(ctx, rec, nil)
		return false
	}
	if err := m.beginAgentOperation(ctx, id, agentOperationReconcile); err != nil {
		// A user operation owns the session now; look again after it ends.
		if errors.Is(err, errAgentOperationInProgress) && !final {
			return true
		}
		m.finishStatusRecovery(ctx, rec, err)
		return false
	}
	err = func() error {
		defer m.endAgentOperation(id, agentOperationReconcile)
		recoveryCtx, cancel := context.WithTimeout(ctx, m.statusVerificationLimit)
		defer cancel()
		return m.checkSessionHealth(recoveryCtx, rec)
	}()
	if err == nil {
		m.finishStatusRecovery(ctx, rec, nil)
		m.logger.Info("reconcile: session health verified on retry", "sessionID", id)
		return false
	}
	retry := !final && ctx.Err() == nil && (m.statusRecoveryReaperFenceActive(id) ||
		domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat && retryableStartupChatCheck(err))
	if !retry {
		m.finishStatusRecovery(ctx, rec, err)
	}
	m.logger.Warn("reconcile: session health retry failed", "sessionID", id, "retrying", retry, "error", err)
	return retry
}

// legacyInterruptedClientSetup matches a synchronous client start that a build
// from before background branch naming checkpointed setup for and then lost to
// a restart. Nothing creates this state any more; such a start was never
// acknowledged, so it is rolled back to keep its client request retryable.
// ponytail: upgrade path for older builds; delete once they are no longer in use.
func legacyInterruptedClientSetup(rec domain.SessionRecord) bool {
	return rec.ClientRequestID != "" && !rec.ClientRequestCommitted && !rec.IsTerminated &&
		rec.Metadata.RuntimeHandleID == "" && rec.Metadata.ProviderConversationID == "" &&
		slices.ContainsFunc(rec.ProvisionSteps, func(step domain.SessionProvisionStep) bool {
			return step.ID == domain.SessionProvisionStepSetup && step.Status == domain.SessionProvisionStepRunning
		})
}

// rollbackLegacyClientSetup reports settled when the session is gone or was
// rolled back; otherwise it returns the current record for the normal check.
func (m *Manager) rollbackLegacyClientSetup(ctx context.Context, rec domain.SessionRecord) (bool, domain.SessionRecord, error) {
	release := sync.OnceFunc(m.acquireWorkspaceGate(rec.ProjectID))
	defer release()
	ctx = context.WithValue(ctx, spawnWorkspaceGateKey{}, release)
	current, found, err := m.store.GetSession(ctx, rec.ID)
	if err != nil || !found {
		return true, current, err
	}
	// An initial spawn can finish while this pass waits for the project gate.
	if !current.CreatedAt.Equal(rec.CreatedAt) || !legacyInterruptedClientSetup(current) {
		return false, current, nil
	}
	rows, isProject, err := m.workspaceProjectRows(ctx, current)
	if err != nil {
		return true, current, err
	}
	root, err := m.workspaceFor(ctx, current)
	if err != nil {
		return true, current, err
	}
	var info *ports.WorkspaceProjectInfo
	if isProject {
		info = &ports.WorkspaceProjectInfo{Root: root, Worktrees: rows}
	}
	// The old build saved this unacknowledged path; clear it so the seed row
	// can be deleted once the worktree is gone.
	m.clearProvisionedWorkspace(ctx, current.ID, current.Metadata.WorkspacePath)
	m.rollbackSeedSpawnWorkspace(ctx, current, root, info, false, false)
	return true, current, nil
}
