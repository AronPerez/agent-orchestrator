// runtime.go - conpty Runtime adapter. Implements ports.Runtime and
// ports.Attacher (see attach.go). Drives sessions via the B3 pty-host over
// loopback TCP, using the B1 protocol and the B2 registry for restart recovery.
package conpty

import (
	"context"
	"log/slog"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty/agentgroup"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty/ptyregistry"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionid"
)

const (
	runtimeLaunchIDEnv    = "AO_RUNTIME_LAUNCH_ID"
	unresolvedHostAddress = ptyregistry.UnresolvedPipePath

	// agentGrace is how long an agent without its pty-host has to end, as its host gives it.
	agentGrace = 500 * time.Millisecond
)

// Ensure Runtime satisfies the port at compile time (Attach in attach.go).
var _ ports.Runtime = (*Runtime)(nil)
var _ ports.RuntimeLaunchCandidateProvider = (*Runtime)(nil)
var _ ports.FencedRuntimeProber = (*Runtime)(nil)
var _ ports.StyledTerminalOutputReader = (*Runtime)(nil)

type runtimeEffectFailure struct {
	err     error
	handle  ports.RuntimeHandle
	effect  ports.RuntimeEffectOutcome
	cleanup ports.RuntimeCleanupOutcome
}

func (e runtimeEffectFailure) Error() string                               { return e.err.Error() }
func (e runtimeEffectFailure) Unwrap() error                               { return e.err }
func (e runtimeEffectFailure) PossibleHandle() ports.RuntimeHandle         { return e.handle }
func (e runtimeEffectFailure) EffectOutcome() ports.RuntimeEffectOutcome   { return e.effect }
func (e runtimeEffectFailure) CleanupOutcome() ports.RuntimeCleanupOutcome { return e.cleanup }

func conptyCreateFailure(err error) error {
	return runtimeEffectFailure{err: err, effect: ports.RuntimeEffectNone, cleanup: ports.RuntimeCleanupNotAttempted}
}

func conptyPartialCreateFailure(err error, handle ports.RuntimeHandle, cleanup ports.RuntimeCleanupOutcome) error {
	return runtimeEffectFailure{err: err, handle: handle, effect: ports.RuntimeEffectPossible, cleanup: cleanup}
}

// hostSession is the in-memory state for a live pty-host connection.
type hostSession struct {
	addr     string
	pid      int
	launchID string
	// hostStart and agent tell the pty-host and its agent from later programs
	// with their numbers. Both are empty when no agent was recorded.
	hostStart string
	agent     agentgroup.Process
	// lost marks a pty-host that was gone when this service found its entry: only
	// its agent is left, and its address may be another host's by now.
	lost bool
	// orphaned is set once a stop killed the pty-host of a running agent, which
	// left the agent to that stop and, should it fail, to the next one.
	orphaned atomic.Bool
	// startedBy is the latest moment the pty-host at pid can have started:
	// when spawn returned it, or (recovered after a restart) when it was
	// registered. A process at pid that started later reused the pid.
	startedBy        time.Time
	currentOwner     bool
	protocolVersion  int
	protocolResolved bool
}

// Options configures the Runtime. All fields are optional; zero values use
// sensible defaults. The Spawner field is injectable for tests.
type Options struct {
	// Spawner overrides the default OS-level process spawner. If nil,
	// defaultSpawnHost is used (Windows-only; returns an error on other OSes).
	Spawner hostSpawner

	// RunFilePath is this daemon instance's running.json path (config.Config.
	// RunFilePath). It scopes the B2 pty-host registry to the same directory,
	// so two AO instances on one machine with different AO_RUN_FILE/
	// AO_DATA_DIR overrides never share one registry -- see
	// ptyregistry.SetRunFilePath. Empty uses the ~/.ao default.
	RunFilePath string

	// HandlePrefix is saved in front of every handle this runtime returns. A
	// handle without it names the same session.
	HandlePrefix string

	// UnregisterHost overrides durable reservation cleanup. It exists for
	// manager-level fault-contract tests; nil uses the registry adapter.
	UnregisterHost func(context.Context, string) error
}

// Runtime is the conpty runtime adapter.
type Runtime struct {
	spawner        hostSpawner
	killHost       func(string) error
	pidIsAlive     func(int) bool
	processFinder  func(int) (processKiller, error)
	registerHost   func(context.Context, ptyregistry.Entry) error
	unregisterHost func(context.Context, string) error
	handlePrefix   string
	// recordAgents is off for an injected spawner, whose hosts name no real agent.
	recordAgents bool
	destroyWait  time.Duration
	destroyPoll  time.Duration
	// processTable reads every process, for RunningWorkloadCommands.
	processTable func(context.Context) ([]procmem.Process, error)

	mu       sync.Mutex
	sessions map[string]*hostSession // sessionID -> live session
}

// New creates a Runtime with the given options.
func New(opts Options) *Runtime {
	ptyregistry.SetRunFilePath(opts.RunFilePath)
	sp := opts.Spawner
	recordAgents := sp == nil && agentgroup.Supported
	if sp == nil {
		sp = defaultSpawnHost
	}
	destroyWait := 500 * time.Millisecond
	if agentgroup.Supported {
		// A pty-host takes up to a second to end an agent that ignores terminate.
		// Killed before that, it leaves the agent running without its group's leader.
		destroyWait = 2 * time.Second
	}
	unregisterHost := ptyregistry.Unregister
	if opts.UnregisterHost != nil {
		unregisterHost = opts.UnregisterHost
	}
	return &Runtime{
		spawner:        sp,
		killHost:       clientKill,
		pidIsAlive:     pidAlive,
		processFinder:  findProcess,
		registerHost:   ptyregistry.Register,
		unregisterHost: unregisterHost,
		handlePrefix:   opts.HandlePrefix,
		recordAgents:   recordAgents,
		destroyWait:    destroyWait,
		destroyPoll:    25 * time.Millisecond,
		processTable:   snapshotProcesses,
		sessions:       make(map[string]*hostSession),
	}
}

// Create spawns a detached pty-host for the session, waits for READY, stores
// the addr+pid in-memory and in the B2 registry, and returns the handle.
// Returns an error if sessionID is invalid, already exists, or spawn fails.
func (r *Runtime) Create(ctx context.Context, cfg ports.RuntimeConfig) (ports.RuntimeHandle, error) {
	id := string(cfg.SessionID)
	// The registry and restore path use the session ID as an exact key.
	if !sessionid.Valid(id) {
		return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: invalid session id %q: must contain only letters, digits, underscores, hyphens, and internal dots", id))
	}
	if cfg.WorkspacePath == "" {
		return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: workspace path required"))
	}
	if len(cfg.Argv) == 0 {
		return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: argv required"))
	}

	existing, resolveErr := r.resolveWithEvidence(ctx, id)
	if resolveErr != nil {
		return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: inspect existing ownership for %q: %w", id, resolveErr))
	}
	if existing != nil {
		alive, err := r.IsAlive(ctx, ports.RuntimeHandle{ID: id})
		if err != nil {
			return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: session %q already exists and cannot be checked: %w", id, err))
		}
		if alive {
			return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: session %q already exists; destroy before re-creating", id))
		}
	}

	r.mu.Lock()
	if current, dup := r.sessions[id]; dup && current != existing {
		r.mu.Unlock()
		return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: session %q already exists; destroy before re-creating", id))
	}
	// Reserve both the in-memory slot and the restart registry before spawning.
	// If the daemon crashes after the child starts but before its PID/address
	// update is durable, a fresh daemon must still see unknown ownership rather
	// than exact absence.
	reservation := &hostSession{
		addr: unresolvedHostAddress, launchID: cfg.Env[runtimeLaunchIDEnv], currentOwner: true,
	}
	r.sessions[id] = reservation
	r.mu.Unlock()
	if err := r.registerHost(ctx, ptyregistry.Entry{
		SessionID: id, PtyHostPID: 0, PipePath: unresolvedHostAddress,
		LaunchID: reservation.launchID, RegisteredAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		r.mu.Lock()
		delete(r.sessions, id)
		r.mu.Unlock()
		return ports.RuntimeHandle{}, conptyCreateFailure(errors.Errorf("conpty: reserve pty-host ownership for %q: %w", id, err))
	}

	opts := HostOptions{StartOnAttach: cfg.StartOnAttach, LazySurface: cfg.LazyStyledOutput, Cols: cfg.InitialCols, Rows: cfg.InitialRows, ReplayFile: cfg.ReplayFile, OutputLines: cfg.OutputLines}
	agentPID := 0
	if r.recordAgents {
		opts.AgentPID = &agentPID
	}
	addr, pid, err := r.spawner(ctx, id, cfg.WorkspacePath, cfg.Argv, cfg.Env, opts)
	spawnedBy := time.Now()
	if err != nil {
		cause := errors.Errorf("conpty: spawn pty-host for %q: %w", id, err)
		handle := ports.RuntimeHandle{ID: r.handlePrefix + id}
		if addr == "" && pid == 0 {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			unregisterErr := r.unregisterHost(cleanupCtx, id)
			cancel()
			if unregisterErr != nil {
				cause = errors.Join(cause, errors.Errorf("remove unused pty-host reservation for %q: %w", id, unregisterErr))
				// Keep the current-owner reservation in memory when durable
				// cleanup fails. A later Destroy can safely retry unregistering
				// it without spawning or killing any process.
				return ports.RuntimeHandle{}, conptyPartialCreateFailure(cause, handle, ports.RuntimeCleanupFailed)
			}
			r.mu.Lock()
			delete(r.sessions, id)
			r.mu.Unlock()
			return ports.RuntimeHandle{}, conptyCreateFailure(cause)
		}
		if addr == "" && pid > 0 {
			// The child started but its READY address was never observed and the
			// spawner could not prove cleanup. Retain its PID and launch fence in
			// both memory and the restart registry. The sentinel address prevents
			// ordinary client traffic while keeping the possible handle probeable.
			sess := &hostSession{addr: unresolvedHostAddress, pid: pid, launchID: cfg.Env[runtimeLaunchIDEnv], currentOwner: true, startedBy: spawnedBy}
			r.mu.Lock()
			r.sessions[id] = sess
			r.mu.Unlock()
			registryErr := r.registerHost(ctx, ptyregistry.Entry{
				SessionID: id, PtyHostPID: pid, PipePath: unresolvedHostAddress,
				LaunchID: sess.launchID, RegisteredAt: time.Now().UTC().Format(time.RFC3339),
			})
			if registryErr != nil {
				cause = errors.Join(cause, errors.Errorf("retain unresolved pty-host ownership for %q: %w", id, registryErr))
			}
			return ports.RuntimeHandle{}, conptyPartialCreateFailure(cause, handle, ports.RuntimeCleanupFailed)
		}
		if addr == "" || pid <= 0 {
			// Some effect was reported but cannot be safely addressed and fenced.
			// Keep the prelaunch reservation rather than converting ambiguity to
			// absence; a later exact owner may replace or explicitly clear it.
			return ports.RuntimeHandle{}, conptyPartialCreateFailure(cause, handle, ports.RuntimeCleanupFailed)
		}
		r.mu.Lock()
		r.sessions[id] = &hostSession{addr: addr, pid: pid, launchID: cfg.Env[runtimeLaunchIDEnv], currentOwner: true, startedBy: spawnedBy}
		r.mu.Unlock()
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*r.destroyWait+time.Second)
		cleanupErr := r.Destroy(cleanupCtx, handle)
		cancel()
		if cleanupErr != nil {
			return ports.RuntimeHandle{}, conptyPartialCreateFailure(errors.Join(cause, cleanupErr), handle, ports.RuntimeCleanupFailed)
		}
		return ports.RuntimeHandle{}, conptyPartialCreateFailure(cause, handle, ports.RuntimeCleanupSucceeded)
	}

	sess := &hostSession{
		addr: addr, pid: pid, launchID: cfg.Env[runtimeLaunchIDEnv], currentOwner: true,
		protocolVersion: conPTYHostProtocolVersion, protocolResolved: true, startedBy: spawnedBy,
	}
	if agentPID > 0 {
		sess.hostStart, sess.agent = agentgroup.Of(pid).Start, agentgroup.Of(agentPID)
	}

	r.mu.Lock()
	r.sessions[id] = sess
	r.mu.Unlock()

	if err := r.registerHost(ctx, ptyregistry.Entry{
		SessionID:    id,
		PtyHostPID:   pid,
		PipePath:     addr, // ponytail: reuse PipePath field for loopback addr
		LaunchID:     sess.launchID,
		RegisteredAt: time.Now().UTC().Format(time.RFC3339),
		AgentPID:     sess.agent.PID,
		AgentStart:   sess.agent.Start,
		HostStart:    sess.hostStart,
	}); err != nil {
		handle := ports.RuntimeHandle{ID: r.handlePrefix + id}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*r.destroyWait+time.Second)
		cleanupErr := r.Destroy(cleanupCtx, handle)
		cancel()
		cause := errors.Errorf("conpty: register pty-host for %q: %w", id, err)
		if cleanupErr != nil {
			return ports.RuntimeHandle{}, conptyPartialCreateFailure(errors.Join(cause, cleanupErr), handle, ports.RuntimeCleanupFailed)
		}
		return ports.RuntimeHandle{}, conptyPartialCreateFailure(cause, handle, ports.RuntimeCleanupSucceeded)
	}

	return ports.RuntimeHandle{ID: r.handlePrefix + id}, nil
}

// LaunchCandidates returns the stable PTY-host handle without touching its
// registry or starting a process.
func (r *Runtime) LaunchCandidates(cfg ports.RuntimeConfig) ([]ports.RuntimeHandle, error) {
	id := string(cfg.SessionID)
	if !sessionid.Valid(id) {
		return nil, errors.Errorf("conpty: invalid session id %q: must contain only letters, digits, underscores, hyphens, and internal dots", id)
	}
	return []ports.RuntimeHandle{{ID: id}}, nil
}

// Destroy gracefully kills the pty-host, then force-kills it when necessary.
// The session remains registered until its PID is confirmed gone so callers
// never receive a false-success teardown while a provider may still be alive.
// Unknown/already-gone sessions remain idempotent. A pty-host that ends by
// itself ends its agent; one that has to be killed leaves that here, as far as the
// agent can be told apart for certain.
func (r *Runtime) Destroy(ctx context.Context, handle ports.RuntimeHandle) error {
	return r.destroy(ctx, handle, false)
}

// DestroyWithLostAgent is Destroy that also ends the agent of a pty-host that
// something else ended, which Destroy takes to have ended with its host.
func (r *Runtime) DestroyWithLostAgent(ctx context.Context, handle ports.RuntimeHandle) error {
	return r.destroy(ctx, handle, true)
}

func (r *Runtime) destroy(ctx context.Context, handle ports.RuntimeHandle, lostAgent bool) error {
	sess, err := r.resolveRecorded(ctx, handle.ID)
	if err != nil {
		return errors.Join(ports.ErrRuntimeProbeInconclusive, errors.Errorf("conpty: resolve runtime %q for destroy: %w", handle.ID, err))
	}
	if sess == nil {
		return nil // complete registry evidence proves the runtime is already gone
	}
	if sess.addr == unresolvedHostAddress && !sess.currentOwner {
		return errors.Errorf("conpty: recovered unresolved ownership for %q cannot be safely killed by PID alone: %w", handle.ID, ports.ErrRuntimeProbeInconclusive)
	}

	gone, agentRuns := false, false
	if sess.agent.PID > 0 {
		if gone, err = r.hostEnded(sess, lostAgent); err != nil {
			return errors.Errorf("conpty: stop %q: %w: %w", handle.ID, err, ports.ErrRuntimeProbeInconclusive)
		}
		// One that ended before is not this stop's to answer for.
		ended, err := sess.agent.Ended()
		agentRuns = err == nil && !ended
	}
	// Ask a READY host to shut down gracefully (triggers shutdown() in Serve).
	// A startup-unresolved host has no safe address; retain the PID fence and
	// proceed directly to the force-kill path.
	var gracefulErr error
	if sess.addr != unresolvedHostAddress && !gone {
		gracefulErr = r.killHost(sess.addr)
	}
	exited, waitErr := r.waitForHostExit(ctx, sess, lostAgent)
	if waitErr != nil {
		return errors.Join(gracefulErr, waitErr)
	}

	var forceErr error
	if !exited {
		if agentRuns {
			sess.orphaned.Store(true)
		}
		process, findErr := r.processFinder(sess.pid)
		if findErr != nil {
			forceErr = errors.Errorf("find pty-host pid %d: %w", sess.pid, findErr)
		} else if err := process.Kill(); err != nil {
			forceErr = errors.Errorf("force-kill pty-host pid %d: %w", sess.pid, err)
		}
		exited, waitErr = r.waitForHostExit(ctx, sess, lostAgent)
		if waitErr != nil {
			return errors.Join(gracefulErr, forceErr, waitErr)
		}
	}
	if !exited {
		return errors.Join(gracefulErr, forceErr, errors.Errorf("conpty: pty-host pid %d is still alive after teardown", sess.pid))
	}
	// A cancelled move answers for all that is left of its agent's group, whoever
	// ended the host or the group's leader.
	if lostAgent || sess.orphaned.Load() {
		if err := sess.agent.EndGroup(ctx, agentGrace); err != nil {
			err = errors.Errorf("conpty: end agent process %d of %q, which outlived its pty-host: %w: %w", sess.agent.PID, handle.ID, err, ports.ErrRuntimeProbeInconclusive)
			if lostAgent {
				return err
			}
			// Only a cancelled move has to answer for its agent. Any other stop ends
			// the session, as it does where no agent was recorded.
			slog.WarnContext(ctx, "conpty: a stopped session may have left its agent running", "error", err)
		}
	}

	id := r.sessionID(handle.ID)
	if err := r.unregisterHost(ctx, id); err != nil {
		return errors.Errorf("conpty: unregister destroyed session %q: %w", handle.ID, err)
	}

	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
	return nil
}

// hostEnded reports whether the recorded pty-host has exited. When its start cannot
// tell, it fails if proof is asked for and goes by the host's number otherwise.
func (r *Runtime) hostEnded(sess *hostSession, proof bool) (bool, error) {
	if sess.agent.PID > 0 && sess.pid > 0 {
		ended, err := agentgroup.Process{PID: sess.pid, Start: sess.hostStart}.Ended()
		if err == nil || proof {
			return ended, err
		}
	}
	return sess.pid <= 0 || !r.pidIsAlive(sess.pid), nil
}

func (r *Runtime) waitForHostExit(ctx context.Context, sess *hostSession, proof bool) (bool, error) {
	if ended, err := r.hostEnded(sess, proof); ended || err != nil {
		return ended, err
	}
	wait := r.destroyWait
	if wait <= 0 {
		return false, nil
	}
	poll := r.destroyPoll
	if poll <= 0 {
		poll = 25 * time.Millisecond
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
			return r.hostEnded(sess, proof)
		case <-ticker.C:
			if ended, err := r.hostEnded(sess, proof); ended || err != nil {
				return ended, err
			}
		}
	}
}

// IsAlive distinguishes three outcomes so the reaper never spuriously reaps a
// live session on a transient probe failure:
//
//   - (true, nil):  the pty-host answered a status probe -> alive.
//   - (false, nil): DEFINITIVELY gone. Either the session resolves to nothing
//     (no in-memory entry and no registry entry), or the dial was refused
//     (nothing listening on the loopback addr).
//   - (false, err): a TRANSIENT probe failure (loopback timeout, connected-
//     then-failed I/O). The reaper records ProbeFailed and retries rather than
//     treating it as a death conclusion.
func (r *Runtime) IsAlive(ctx context.Context, handle ports.RuntimeHandle) (bool, error) {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return false, err
	}
	if sess == nil {
		return false, nil // no in-memory entry, no registry entry -> definitively gone
	}
	if sess.addr == unresolvedHostAddress {
		if sess.pid <= 0 || r.pidIsAlive(sess.pid) {
			return false, errors.Errorf("conpty: pty-host pid %d started without a READY address: %w", sess.pid, ports.ErrRuntimeProbeInconclusive)
		}
		return false, nil
	}
	return clientIsAlive(sess.addr)
}

// IsChildAlive reads the child status, unlike IsAlive which also returns true
// for a host retaining scrollback after exit. Unresolved hosts remain unknown.
func (r *Runtime) IsChildAlive(ctx context.Context, handle ports.RuntimeHandle) (bool, error) {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return false, err
	}
	if sess == nil {
		return false, nil
	}
	if sess.addr == unresolvedHostAddress {
		if sess.pid <= 0 || r.pidIsAlive(sess.pid) {
			return false, errors.Errorf("conpty: child status unavailable for unresolved pty-host pid %d: %w", sess.pid, ports.ErrRuntimeProbeInconclusive)
		}
		return false, nil
	}
	status, hostAlive, err := clientStatusContext(ctx, sess.addr)
	if err != nil || !hostAlive {
		return false, err
	}
	if !status.Alive && status.ExitCode == nil {
		return false, errors.Errorf("conpty: child status lacks exit evidence: %w", ports.ErrRuntimeProbeInconclusive)
	}
	return status.Alive, nil
}

// IsUnsupervisedReviewerAlive uses the PTY host's child status for legacy
// reviewers that predate the AO supervisor wrapper.
func (r *Runtime) IsUnsupervisedReviewerAlive(ctx context.Context, handle ports.RuntimeHandle) (bool, error) {
	return r.IsChildAlive(ctx, handle)
}

// ProbeFencedRuntime returns liveness evidence for the exact fenced runtime identity.
func (r *Runtime) ProbeFencedRuntime(ctx context.Context, ref ports.FencedRuntimeRef) ports.FencedProbeResult {
	sessionID := r.sessionID(string(ref.SessionID))
	if sessionID == "" || ref.Generation == "" || r.sessionID(ref.Handle.ID) != sessionID {
		return ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonIdentityMissing}
	}
	sess, err := r.resolveWithEvidence(ctx, ref.Handle.ID)
	if err != nil {
		reason := ports.FencedReasonRegistryUnreadable
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			reason = ports.FencedReasonProbeFailed
		} else if errors.Is(err, ptyregistry.ErrRegistryMalformed) {
			reason = ports.FencedReasonRegistryMalformed
		}
		return ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: reason}
	}
	if sess == nil {
		return ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
	}
	if sess.launchID == "" {
		return ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonIdentityMissing}
	}
	if sess.launchID != ref.Generation {
		return ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonGenerationMismatch}
	}
	if sess.addr == unresolvedHostAddress {
		if sess.pid <= 0 || r.pidIsAlive(sess.pid) {
			return ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
		}
		return ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
	}
	status, hostAlive, err := clientStatusContext(ctx, sess.addr)
	if err != nil || !hostAlive {
		return ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
	}
	if status.Alive {
		return ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
	}
	if status.ExitCode != nil {
		return ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
	}
	return ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
}

// IsSupervisedProcessAlive uses the pty-host's child status. For a supervised
// launch that child is the AO supervisor, whose lifetime matches the managed
// agent process. When a generation ref is supplied, the launch id captured at
// Create (and persisted in the recovery registry) must match exactly.
func (r *Runtime) IsSupervisedProcessAlive(ctx context.Context, handle ports.RuntimeHandle, ref ports.SupervisedProcessRef) (bool, error) {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return false, errors.Errorf("conpty: resolve supervised runtime %q: %w", handle.ID, err)
	}
	if sess == nil {
		return false, nil
	}
	if ref.SessionID != "" && r.sessionID(string(ref.SessionID)) != r.sessionID(handle.ID) {
		return false, nil
	}
	if ref.LaunchID != "" && (sess.launchID == "" || sess.launchID != ref.LaunchID) {
		return false, nil
	}
	status, hostAlive, err := clientStatus(sess.addr)
	if err != nil {
		return false, err
	}
	if !hostAlive {
		return false, nil
	}
	return status.Alive, nil
}

// IsExactSupervisedProcessAlive has the same implementation on ConPTY because
// the pty-host registry already fences its one child by the exact launch id.
func (r *Runtime) IsExactSupervisedProcessAlive(ctx context.Context, handle ports.RuntimeHandle, ref ports.SupervisedProcessRef) (bool, error) {
	if ref.SessionID == "" || ref.LaunchID == "" {
		return false, errors.New("conpty: exact supervisor session and launch are required")
	}
	return r.IsSupervisedProcessAlive(ctx, handle, ref)
}

// ProcessRootPIDs returns the PTY host pid so memory accounting can walk the
// agent process tree it supervises. An unregistered session yields no pids.
func (r *Runtime) ProcessRootPIDs(ctx context.Context, handle ports.RuntimeHandle) ([]int, error) {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return nil, errors.Errorf("conpty: resolve runtime %q: %w", handle.ID, err)
	}
	if sess == nil || sess.pid <= 0 {
		return nil, nil
	}
	return []int{sess.pid}, nil
}

// BoundedProcessRoots is ProcessRootPIDs with the latest moment the pty-host
// can have started, so a caller can tell the host from a process that reused
// its pid after the host exited without being unregistered.
func (r *Runtime) BoundedProcessRoots(ctx context.Context, handle ports.RuntimeHandle) ([]ports.ProcessRoot, error) {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return nil, errors.Errorf("conpty: resolve runtime %q: %w", handle.ID, err)
	}
	if sess == nil || sess.pid <= 0 {
		return nil, nil
	}
	if sess.startedBy.IsZero() {
		return nil, errors.Errorf("conpty: no start bound for pty-host %d of %q", sess.pid, handle.ID)
	}
	return []ports.ProcessRoot{{PID: sess.pid, StartedBy: sess.startedBy}}, nil
}

// HasSupervisedProcessRecord reports whether this handle was created with an
// AO-managed launch generation. An empty generation identifies pre-supervisor
// sessions that still need the legacy child-liveness probe.
func (r *Runtime) HasSupervisedProcessRecord(ctx context.Context, handle ports.RuntimeHandle) (bool, error) {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return false, errors.Errorf("conpty: resolve supervised runtime %q: %w", handle.ID, err)
	}
	return sess != nil && strings.TrimSpace(sess.launchID) != "", nil
}

// SendMessage chunks message and writes it to the pty-host followed by Enter.
func (r *Runtime) SendMessage(ctx context.Context, handle ports.RuntimeHandle, message string) error {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return errors.Errorf("conpty: resolve runtime %q for message: %w", handle.ID, err)
	}
	if sess == nil {
		return errors.Errorf("conpty: session %q: %w", handle.ID, ports.ErrRuntimeUnavailable)
	}
	return classifyHostFailure(handle.ID, clientSendMessage(sess.addr, message))
}

// Interrupt sends Ctrl-C to the PTY without tearing down the terminal host.
func (r *Runtime) Interrupt(ctx context.Context, handle ports.RuntimeHandle) error {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return errors.Errorf("conpty: resolve runtime %q for interrupt: %w", handle.ID, err)
	}
	if sess == nil {
		return errors.Errorf("conpty: session %q: %w", handle.ID, ports.ErrRuntimeUnavailable)
	}
	return classifyHostFailure(handle.ID, clientSendInput(sess.addr, "\x03"))
}

// SendInput writes raw terminal input without appending Enter. It is intended
// for TUI keybindings such as Escape rather than prompt text.
func (r *Runtime) SendInput(ctx context.Context, handle ports.RuntimeHandle, input string) error {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return errors.Errorf("conpty: resolve runtime %q for input: %w", handle.ID, err)
	}
	if sess == nil {
		return errors.Errorf("conpty: session %q: %w", handle.ID, ports.ErrRuntimeUnavailable)
	}
	return classifyHostFailure(handle.ID, clientSendInput(sess.addr, input))
}

// GetOutput returns the last lines lines from the pty-host ring buffer.
func (r *Runtime) GetOutput(ctx context.Context, handle ports.RuntimeHandle, lines int) (string, error) {
	if lines <= 0 {
		return "", errors.Errorf("conpty: lines must be > 0")
	}
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return "", errors.Errorf("conpty: resolve runtime %q for output: %w", handle.ID, err)
	}
	if sess == nil {
		return "", errors.Errorf("conpty: session %q: %w", handle.ID, ports.ErrRuntimeUnavailable)
	}
	out, err := clientGetOutput(ctx, sess.addr, lines)
	return out, classifyHostFailure(handle.ID, err)
}

// GetStyledOutput returns the current rendered ConPTY viewport with ANSI cell
// styles preserved. The pty-host owns the screen model so this remains valid
// across daemon restarts and never substitutes the raw scrollback ring.
func (r *Runtime) GetStyledOutput(ctx context.Context, handle ports.RuntimeHandle, lines int) (string, error) {
	if lines <= 0 {
		return "", errors.Errorf("conpty: lines must be > 0")
	}
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return "", errors.Errorf("conpty: resolve runtime %q for styled output: %w", handle.ID, err)
	}
	if sess == nil {
		return "", errors.Errorf("conpty: session %q: %w", handle.ID, ports.ErrRuntimeUnavailable)
	}
	protocolVersion, err := r.resolveHostProtocol(ctx, sess)
	if err != nil {
		return "", err
	}
	if protocolVersion < conPTYStyledOutputProtocolVersion {
		return "", errors.Errorf("conpty: pty-host protocol version %d: %w",
			protocolVersion, ports.ErrStyledTerminalOutputUnavailable)
	}
	styled, err := clientGetStyledOutput(ctx, sess.addr, lines)
	return styled, classifyHostFailure(handle.ID, err)
}

// classifyHostFailure carries clientStatusContext's dial reading onto the
// command paths: a refused connection means nothing is listening on the host's
// address, which is exactly as knowable when SendMessage hits it as when the
// liveness probe does. Without it a send into a dead pty-host returned a bare
// "connection refused", which the session service could only render as an
// opaque 500 with the cause left in the daemon log.
//
// Only the definitive reading is labelled. A timeout or a post-connect protocol
// failure passes through unchanged rather than being relabelled as a
// reachability fact it does not prove.
func classifyHostFailure(id string, err error) error {
	if err == nil || !isConnRefused(err) {
		return err
	}
	return errors.Errorf("conpty: session %q: %w: %w", id, ports.ErrRuntimeUnavailable, err)
}

// resolveHostProtocol negotiates capabilities when a daemon adopts a detached
// pty-host from the recovery registry. Hosts created by this Runtime already
// have a known version. Older hosts omit protocolVersion from MsgStatusRes, so
// they resolve to version zero without receiving an unsupported styled-output
// request or incurring that request's timeout on every drain poll.
func (r *Runtime) resolveHostProtocol(ctx context.Context, sess *hostSession) (int, error) {
	r.mu.Lock()
	if sess.protocolResolved {
		version := sess.protocolVersion
		r.mu.Unlock()
		return version, nil
	}
	r.mu.Unlock()

	status, hostAlive, err := clientStatusContext(ctx, sess.addr)
	if err != nil {
		return 0, errors.Errorf("conpty: negotiate pty-host protocol: %w", err)
	}
	if !hostAlive {
		return 0, errors.New("conpty: negotiate pty-host protocol: host is not reachable")
	}

	r.mu.Lock()
	if !sess.protocolResolved {
		sess.protocolVersion = status.ProtocolVersion
		sess.protocolResolved = true
	}
	version := sess.protocolVersion
	r.mu.Unlock()
	return version, nil
}

func (r *Runtime) sessionID(handleID string) string {
	return strings.TrimPrefix(handleID, r.handlePrefix)
}

// resolveWithEvidence looks up a session by handle or session id: first the
// in-memory map, then the B2 registry (for daemon-restart recovery). It returns nil only when a
// complete, uncancelled registry scan proves the session is absent, or that its
// pty-host was gone when this service found it.
func (r *Runtime) resolveWithEvidence(ctx context.Context, id string) (*hostSession, error) {
	sess, err := r.resolveRecorded(ctx, id)
	if err != nil || sess == nil || sess.lost {
		return nil, err
	}
	return sess, nil
}

// resolveRecorded is resolveWithEvidence that also returns a lost pty-host, for
// the agent it may have left running.
func (r *Runtime) resolveRecorded(ctx context.Context, id string) (*hostSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id = r.sessionID(id)
	r.mu.Lock()
	sess, exists := r.sessions[id]
	r.mu.Unlock()
	if sess != nil {
		return sess, nil
	}
	if exists {
		return nil, errors.New("conpty: runtime creation is still unresolved")
	}

	// Registry fallback: scan for the entry by session id.
	entries, complete, err := ptyregistry.Scan(ctx)
	if err != nil {
		return nil, err
	}
	if !complete {
		return nil, errors.New("conpty: pty registry scan incomplete")
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.SessionID != id {
			continue
		}
		recovered := &hostSession{addr: e.PipePath, pid: e.PtyHostPID, launchID: e.LaunchID, hostStart: e.HostStart, agent: e.Agent()}
		if registered, err := time.Parse(time.RFC3339, e.RegisteredAt); err == nil {
			// RegisteredAt is truncated to the second; the host started at most
			// within that second.
			recovered.startedBy = registered.Add(time.Second)
		}
		if recovered.agent.PID > 0 && e.HostEnded() {
			recovered.lost = true
			return recovered, nil
		}
		// Re-populate the map so subsequent calls skip the file scan.
		r.mu.Lock()
		// Only store if another goroutine hasn't beaten us.
		if r.sessions[id] == nil {
			r.sessions[id] = recovered
		} else {
			recovered = r.sessions[id]
		}
		r.mu.Unlock()
		return recovered, nil
	}
	return nil, nil
}

// findProcess wraps os.FindProcess to make it swappable in tests.
// ponytail: direct call; no interface needed at this scale.
func findProcess(pid int) (processKiller, error) {
	p, err := osProcessFinder(pid)
	return p, err
}

// processKiller is the subset of *os.Process used by Destroy.
type processKiller interface {
	Kill() error
}

// osProcessFinder is the production implementation; tests may replace it.
// The real defaultOSProcessFinder is in pidalive_unix.go / pidalive_windows.go
// (same files that provide pidAlive).
var osProcessFinder = defaultOSProcessFinder

var _ ports.TerminalForegroundWatcher = (*Runtime)(nil)

// WatchTerminalForeground streams the host's foreground program and activity.
func (r *Runtime) WatchTerminalForeground(ctx context.Context, handle ports.RuntimeHandle, fn func(ports.TerminalForeground)) error {
	// ConPTY has no process groups, so its host would hold the watch open
	// without ever sending a reading.
	if goruntime.GOOS == "windows" {
		return errors.Errorf("conpty: no foreground process group on windows: %w", ports.ErrTerminalForegroundUnavailable)
	}
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return errors.Errorf("conpty: resolve runtime %q for foreground: %w", handle.ID, err)
	}
	if sess == nil {
		return errors.Errorf("conpty: session %q not found: %w", handle.ID, ports.ErrTerminalForegroundUnavailable)
	}
	protocolVersion, err := r.resolveHostProtocol(ctx, sess)
	if err != nil {
		return err
	}
	if protocolVersion < conPTYForegroundProtocolVersion {
		return errors.Errorf("conpty: pty-host protocol version %d: %w", protocolVersion, ports.ErrTerminalForegroundUnavailable)
	}
	return clientWatchForeground(ctx, sess.addr, func(state ForegroundPayload) {
		fn(ports.TerminalForeground{PGID: state.PGID, Argv: state.Argv, Busy: state.Busy, EchoOnly: state.EchoOnly})
	})
}

var _ ports.TerminalTitleWatcher = (*Runtime)(nil)

// WatchTerminalTitle streams the title the host's program last set.
func (r *Runtime) WatchTerminalTitle(ctx context.Context, handle ports.RuntimeHandle, fn func(string)) error {
	sess, err := r.resolveWithEvidence(ctx, handle.ID)
	if err != nil {
		return errors.Errorf("conpty: resolve runtime %q for title: %w", handle.ID, err)
	}
	if sess == nil {
		return errors.Errorf("conpty: session %q not found: %w", handle.ID, ports.ErrTerminalTitleUnavailable)
	}
	protocolVersion, err := r.resolveHostProtocol(ctx, sess)
	if err != nil {
		return err
	}
	if protocolVersion < conPTYTitleProtocolVersion {
		return errors.Errorf("conpty: pty-host protocol version %d: %w", protocolVersion, ports.ErrTerminalTitleUnavailable)
	}
	return clientWatchTitle(ctx, sess.addr, func(state TitlePayload) { fn(state.Title) })
}
