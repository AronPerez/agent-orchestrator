package lifecycle

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionguard"
)

// NudgeSession sends one unsolicited supervision message through the ordinary
// just-in-time lifecycle guard. It may steer an active turn (needed for a
// deadline wrap-up), but still refuses input and permission waits.
func (m *Manager) NudgeSession(ctx context.Context, id domain.SessionID, key, message string) (bool, error) {
	if m == nil || m.guard == nil {
		return false, nil
	}
	outcome, err := m.guard.NudgeCoordination(ctx, id, domain.WrapSessionDelivery(key, message), m.steerActive)
	return coordinationNudgeSent(outcome, err), err
}

// NudgeIdleSession is NudgeSession with active-turn steering disabled. Stall
// supervision uses it so a worker that resumed after the coordinator's earlier
// idle read cannot receive a stale "continue" message mid-turn.
func (m *Manager) NudgeIdleSession(ctx context.Context, id domain.SessionID, key, message string) (bool, error) {
	if m == nil || m.guard == nil {
		return false, nil
	}
	outcome, err := m.guard.NudgeCoordination(ctx, id, domain.WrapSessionDelivery(key, message), nil)
	return coordinationNudgeSent(outcome, err), err
}

func coordinationNudgeSent(outcome sessionguard.Outcome, err error) bool {
	if outcome != sessionguard.Sent {
		return false
	}
	// DeliveryUnconfirmed is the one messenger error that follows a pane
	// write. Other errors are definite refusals or pre-write failures and must
	// remain retryable by the contract coordinator.
	return err == nil || errors.Is(err, ports.ErrDeliveryUnconfirmed)
}

// SetExitInspector wires the supervised-process liveness probe used to refuse
// a hook-reported exit for an agent that is provably still alive (#114,
// effects 3+4). Wired once during daemon assembly.
func (m *Manager) SetExitInspector(insp ports.ExactSupervisedProcessInspector) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.exitInspector = insp
}

// agentProvablyAlive reports whether the session's exact supervised agent
// process is confirmed alive right now. Anything short of a clean, fully
// identified "alive" answers false: an inspection error is never a liveness
// verdict (ports/outbound.go says exactly this for the sibling interface), and
// a false here merely applies the exit as it always did.
//
// Callers must NOT hold m.mu -- the probe may shell out to ps.
func (m *Manager) agentProvablyAlive(ctx context.Context, rec domain.SessionRecord) bool {
	m.mu.Lock()
	insp := m.exitInspector
	m.mu.Unlock()
	if insp == nil || rec.Metadata.RuntimeHandleID == "" || rec.Metadata.RuntimeLaunchID == "" {
		return false
	}
	alive, err := insp.IsExactSupervisedProcessAlive(ctx,
		ports.RuntimeHandle{ID: rec.Metadata.RuntimeHandleID},
		ports.SupervisedProcessRef{SessionID: rec.ID, LaunchID: rec.Metadata.RuntimeLaunchID})
	return err == nil && alive
}

// ClearStaleExit revives a session whose exited state is provably false -- the
// supervised agent is alive right now. It exists for sessions poisoned before
// the ApplyActivitySignal gate shipped (#114 effect 4: the exited belief is
// self-sealing, because an idle agent fires no hooks to correct it and AO
// refuses the send that would make it act), and for the gate's probe race
// window.
//
// Returns true only when it actually flipped exited -> idle. The probe runs
// before m.mu because it may shell out; mutate re-checks under the lock, so a
// real exit landing in between wins.
func (m *Manager) ClearStaleExit(ctx context.Context, id domain.SessionID) (bool, error) {
	rec, ok, err := m.store.GetSession(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	if rec.IsTerminated || rec.Activity.State != domain.ActivityExited {
		return false, nil
	}
	if !m.agentProvablyAlive(ctx, rec) {
		return false, nil
	}
	cleared := false
	err = m.mutate(ctx, id, func(cur domain.SessionRecord, now time.Time) (domain.SessionRecord, bool) {
		if cur.IsTerminated || cur.Activity.State != domain.ActivityExited {
			return cur, false
		}
		next := cur
		// Idle, not active: the measured #114 canary left the real agent sitting
		// idle, and idle is what message-delivery readiness polls for.
		next.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: now}
		cleared = true
		return next, true
	})
	if err != nil {
		return false, err
	}
	if cleared {
		slog.Default().Info("lifecycle: cleared a stale exited state for a provably-alive agent",
			"session", id, "reason", "stale_exit_cleared")
	}
	return cleared, nil
}

func (m *Manager) runtimeObservationInProgress(id domain.SessionID) bool {
	m.operationGateMu.RLock()
	gate := m.operationGate
	m.operationGateMu.RUnlock()
	if gate == nil {
		return false
	}
	if observationGate, ok := gate.(sessionObservationGate); ok {
		return observationGate.SessionObservationInProgress(id)
	}
	return gate.SessionMutationInProgress(id)
}

func (m *Manager) runtimeOwnershipObservationInProgress(id domain.SessionID) bool {
	m.operationGateMu.RLock()
	gate := m.operationGate
	m.operationGateMu.RUnlock()
	if gate == nil {
		return false
	}
	if ownershipGate, ok := gate.(sessionOwnershipObservationGate); ok {
		return ownershipGate.SessionOwnershipObservationInProgress(id)
	}
	if observationGate, ok := gate.(sessionObservationGate); ok {
		return observationGate.SessionObservationInProgress(id)
	}
	return false
}

// RuntimeUnreachable reports whether the last runtime observation for id failed
// to reach its runtime. It is a reachability fact, never a death conclusion:
// callers may tell the user AO cannot see the session, but must not terminate,
// recreate, or archive it on this alone.
func (m *Manager) RuntimeUnreachable(id domain.SessionID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, unreachable := m.unreachableRuntimes[id]
	return unreachable
}

// isAuthoritativeExitEvent reports the exit events AO produces itself, which
// must never be second-guessed by a liveness probe (#114).
//
//   - process-exited: the supervisor's own wait4 report (cli/agent_process.go).
//     It IS the process that reaped the agent.
//   - chat.controller.stopped: the chat controller observing its own provider
//     stream end (service/chat/controller.go), already fenced by
//     ControllerGeneration.
//
// Everything else carrying an exited state arrives from a harness hook, and a
// hook is a claim by whichever process happened to fire it. Add to this list
// only events AO itself emits from a fact it observed directly -- gating one of
// those risks a session that can never be marked exited, which is worse than
// the nested-agent hijack this guard exists to stop.
func isAuthoritativeExitEvent(event string) bool {
	return event == "process-exited" || event == "chat.controller.stopped"
}

// signalCWDBelongsToSession reports whether an activity signal's reporting agent
// could be the session's own agent, judged by its working directory.
//
// Absent facts are always accepted: a harness that does not report a cwd, or a
// session with no recorded workspace, must keep behaving exactly as before.
//
// A lexical miss is not yet a rejection. AO records a workspace path, while a
// harness reports whatever the OS hands back for its own process, and those two
// can name the same directory in different forms — a symlinked component is the
// common one. The tmux runtime already resolves both sides before comparing a
// pane's cwd against the requested workspace (adapters/runtime/tmux.sameDirectory)
// for exactly this reason. Rejecting on a form mismatch would silently drop every
// signal a live session produces, which is a worse failure than the nested agent
// this guard exists to catch.
func signalCWDBelongsToSession(workspacePath, agentCWD string) bool {
	if workspacePath == "" || agentCWD == "" {
		return true
	}
	if pathContainsSignalCWD(workspacePath, agentCWD) {
		return true
	}
	return pathContainsSignalCWD(resolvedForCompare(workspacePath), resolvedForCompare(agentCWD))
}

func pathContainsSignalCWD(workspacePath, agentCWD string) bool {
	workspace := filepath.Clean(workspacePath)
	cwd := filepath.Clean(agentCWD)
	if cwd == workspace {
		return true
	}
	rel, err := filepath.Rel(workspace, cwd)
	if err != nil {
		// Not comparable (different volumes on Windows): do not invent a rejection.
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvedForCompare returns path with its symlinks resolved, or path unchanged
// when it cannot be resolved — an unresolvable path simply keeps the lexical
// verdict rather than turning into a different answer.
func resolvedForCompare(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// #114 effects 3+4: a nested agent inheriting AO_SESSION_ID can report a
// SessionEnd for a parent whose real agent is alive and idle -- measured on
// a live session, which then refused every send with AGENT_EXITED. A hook is
// only a claim; the supervisor is the authority. Probe before accepting a
// hook-driven exit, and only a hook-driven one (see isAuthoritativeExitEvent).
//
// Probing before m.mu is deliberate: the probe may shell out to ps, and this
// reducer must not hold its lock across that. The window between probe and
// write is closed by the supervisor's own process-exited report and by the
// reaper, both of which still land.
func (m *Manager) dropHookExitForLiveAgent(ctx context.Context, id domain.SessionID, s ports.ActivitySignal) bool {
	if s.Valid && s.State == domain.ActivityExited && !isAuthoritativeExitEvent(s.Event) {
		if rec, ok, err := m.store.GetSession(ctx, id); err == nil && ok && m.agentProvablyAlive(ctx, rec) {
			slog.Default().Warn("lifecycle: dropped hook-reported exit for a provably-alive agent",
				"session", id, "event", s.Event, "launch", s.LaunchID,
				"reason", "stale_exit_dropped")
			return true
		}
	}
	return false
}

// A nested agent process — one an agent spawns from inside its own session —
// inherits AO_SESSION_ID and AO_RUNTIME_LAUNCH_ID from its parent, so the
// launch fence above cannot tell it apart from the session's real agent. Its
// hooks then speak for the session: they overwrite the resume handle
// (AgentSessionID / NativeTranscriptPath) with a throwaway conversation, and
// its SessionEnd reports the session as exited while the real agent is still
// alive and idle — after which AO refuses to deliver messages to it.
//
// The session's own agent is launched by AO with its cwd inside the session
// workspace, and a provider reports the launch cwd rather than the shell's, so
// a signal from outside the workspace cannot be that agent.
//
// This does not catch a nested agent invoked with the workspace as its cwd;
// that case still needs process identity AO does not have today (fork #114).
//
// A false rejection here would strand the session exactly as a dropped hook
// does, and it drops the signal rather than failing the caller, so it is
// logged: a guard nobody can observe rejecting is a guard nobody can debug.
func (m *Manager) dropOutsideWorkspaceSignalLocked(id domain.SessionID, rec domain.SessionRecord, s ports.ActivitySignal) bool {
	if !signalCWDBelongsToSession(rec.Metadata.WorkspacePath, s.AgentCWD) {
		m.mu.Unlock()
		slog.Default().Warn("lifecycle: dropped activity signal from outside the session workspace",
			"session", id, "workspace", rec.Metadata.WorkspacePath, "agent_cwd", s.AgentCWD,
			"event", s.Event, "launch", s.LaunchID)
		return true
	}
	return false
}
