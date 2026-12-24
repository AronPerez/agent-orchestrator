package review

import (
	"context"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// forceStopHooks are the operating-system edges of ForceStop, injectable so
// tests can model a runtime that leaves processes behind.
type forceStopHooks struct {
	identities func(context.Context) (map[int]procmem.Identity, error)
	kill       func(pid int) error
	// freeze is nil where the platform cannot stop a process (Windows).
	freeze func(pid int) error
	wait   time.Duration
	poll   time.Duration
}

func defaultForceStopHooks() forceStopHooks {
	d := proctree.DefaultHooks()
	return forceStopHooks{identities: d.Identities, kill: d.Kill, freeze: d.Freeze, wait: d.Wait, poll: d.Poll}
}

func (h forceStopHooks) tree() proctree.Hooks {
	return proctree.Hooks{Identities: h.identities, Kill: h.kill, Freeze: h.freeze, Wait: h.wait, Poll: h.poll}
}

// capturedProcess is one reviewer process.
type capturedProcess = proctree.Process

// forceStopState remembers, per reviewer handle, the captured processes a
// force-stop could not confirm gone. A retry cannot rediscover them: the
// first attempt already tore down the runtime that knew their roots.
type forceStopState struct {
	mu        sync.Mutex
	survivors map[string][]capturedProcess
}

func (s *forceStopState) take(handleID string) []capturedProcess {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.survivors[handleID]
}

func (s *forceStopState) keep(handleID string, survivors []capturedProcess) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.survivors == nil {
		s.survivors = map[string][]capturedProcess{}
	}
	if len(survivors) == 0 {
		delete(s.survivors, handleID)
		return
	}
	s.survivors[handleID] = survivors
}

func (l *agentLauncher) forceStopHooks() forceStopHooks {
	if l.forceStop.identities == nil {
		return defaultForceStopHooks()
	}
	return l.forceStop
}

// ForceStop destroys a reviewer and every process in its tree, and reports
// whether the stop is confirmed. Destroying the runtime ends its host and AO's
// supervisor, but an agent process that cannot react (stopped, or ignoring
// its hangup) can outlive them, reparented and still working. So the tree is
// captured first, from one consistent reading of each process's parent and
// start identity; the runtime is torn down only once that capture is
// trustworthy; each survivor that is still the same process is killed; and the
// stop is confirmed only once every captured process is gone. A process whose
// identity cannot be read is never killed and never counted as gone.
// Processes not yet confirmed gone are carried into the next attempt.
func (l *agentLauncher) ForceStop(ctx context.Context, handleID string) (bool, error) {
	if handleID == "" {
		return true, nil
	}
	if reviewID, ok := reviewerChatID(handleID); ok && l.chat != nil {
		if err := l.chat.StopReviewChat(ctx, reviewID); err != nil {
			return false, err
		}
		return !l.chat.ReviewChatAlive(reviewID), nil
	}
	hooks := l.forceStopHooks()
	handle := ports.RuntimeHandle{ID: handleID}
	previous := l.stops.take(handleID)
	tree, captureErr := l.captureReviewerTree(ctx, handle, hooks)
	if captureErr != nil {
		// Nothing trustworthy is known about the runtime's current tree, and
		// tearing it down now would lose its roots for good. That holds even
		// with survivors from an earlier attempt: a torn-down runtime reports
		// no roots rather than an error, so a runtime that errors may be a
		// replacement reviewer on the same handle. Stop only the survivors
		// already known by identity, and leave the runtime for a later pass.
		if _, err := l.stopCaptured(ctx, handleID, previous, hooks); err != nil {
			captureErr = errors.Join(captureErr, err)
		}
		return false, errors.Errorf("capture reviewer process tree: %w", captureErr)
	}
	tree = proctree.Merge(previous, tree)
	if hooks.freeze != nil {
		// The reviewer keeps running between the capture and its teardown and
		// may spawn a tool there, possibly in its own session. Once its
		// parent dies the tool is reparented and its ancestry lost, so freeze
		// the whole tree first: stopped processes cannot spawn, and their
		// children keep a live parent, so re-reading until nothing new shows
		// up yields every descendant.
		frozen, err := proctree.FreezeTree(ctx, tree, hooks.tree())
		if err != nil {
			l.stops.keep(handleID, frozen)
			return false, errors.Errorf("freeze reviewer process tree: %w", err)
		}
		tree = frozen
	}
	// Kill the whole tree before tearing the runtime down, so nothing it
	// spawns can outlive the ownership roots unseen.
	stopped, err := l.stopCaptured(ctx, handleID, tree, hooks)
	destroyErr := l.runtime.Destroy(ctx, handle)
	if err != nil || !stopped {
		return false, errors.Join(err, destroyErr)
	}
	if destroyErr != nil {
		return false, destroyErr
	}
	return true, nil
}

// StopSurvivors kills only the processes an earlier force-stop of handleID
// captured and could not confirm gone, without touching the runtime: a newer
// reviewer may own that handle now. It reports whether none remain.
func (l *agentLauncher) StopSurvivors(ctx context.Context, handleID string) (bool, error) {
	return l.stopCaptured(ctx, handleID, l.stops.take(handleID), l.forceStopHooks())
}

func (l *agentLauncher) stopCaptured(ctx context.Context, handleID string, tree []capturedProcess, hooks forceStopHooks) (bool, error) {
	remaining, err := proctree.Kill(ctx, tree, hooks.tree())
	l.stops.keep(handleID, remaining)
	if err != nil {
		return false, err
	}
	if len(remaining) > 0 {
		pids := make([]int, 0, len(remaining))
		for _, p := range remaining {
			pids = append(pids, p.PID)
		}
		return false, errors.Errorf("reviewer processes not confirmed gone after force-stop: %v", pids)
	}
	return true, nil
}

// captureReviewerTree returns every process at or below the runtime's roots,
// from one Identities reading so tree membership and start identity describe
// the same processes. A runtime that reports no roots has nothing running. A
// member whose identity cannot be read makes the capture untrustworthy.
func (l *agentLauncher) captureReviewerTree(ctx context.Context, handle ports.RuntimeHandle, hooks forceStopHooks) ([]capturedProcess, error) {
	bounded, err := l.reviewerRoots(ctx, handle)
	if err != nil {
		return nil, err
	}
	if len(bounded) == 0 {
		return nil, nil
	}
	identities, err := hooks.identities(ctx)
	if err != nil {
		return nil, err
	}
	return proctree.Capture(identities, bounded)
}

// reviewerRoots returns the runtime's process-tree roots, with start bounds
// when the runtime can vouch for them.
func (l *agentLauncher) reviewerRoots(ctx context.Context, handle ports.RuntimeHandle) ([]ports.ProcessRoot, error) {
	if inspector, ok := l.runtime.(ports.RuntimeProcessRootBoundInspector); ok {
		return inspector.BoundedProcessRoots(ctx, handle)
	}
	inspector, ok := l.runtime.(ports.RuntimeProcessRootInspector)
	if !ok {
		return nil, errors.New("runtime cannot report its process roots")
	}
	pids, err := inspector.ProcessRootPIDs(ctx, handle)
	if err != nil {
		return nil, err
	}
	roots := make([]ports.ProcessRoot, 0, len(pids))
	for _, pid := range pids {
		roots = append(roots, ports.ProcessRoot{PID: pid})
	}
	return roots, nil
}
