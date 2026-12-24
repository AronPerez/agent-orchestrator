// Package proctree captures a process tree by pid and start identity, so it can
// be ended without ever signalling a process that only reused a pid.
package proctree

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// ErrHoldsSelf refuses to end a tree that holds this process.
var ErrHoldsSelf = errors.New("this service runs under the agent it was asked to end")

// Process is one captured process, identified by pid and start identity. The
// start identity survives exec (so a process that changes its command line is
// still ours) and changes when the pid is reused (so another process never is).
type Process struct {
	PID   int
	Start string
	// StartedAt is the wall-clock start, used to tell a captured process's
	// real children from a later process that reused a pid.
	StartedAt time.Time
}

// Hooks are the operating-system edges of ending a tree, injectable so tests
// can model processes that are left behind.
type Hooks struct {
	Identities func(context.Context) (map[int]procmem.Identity, error)
	Kill       func(pid int) error
	// Freeze stops a process without ending it (SIGSTOP), so it can no longer
	// spawn anything while its tree is captured. Nil where the platform has no
	// such signal (Windows, which keeps a dead parent's pid on its children
	// instead).
	Freeze func(pid int) error
	// Resume lets a frozen process run again.
	Resume func(pid int) error
	Wait   time.Duration
	Poll   time.Duration
}

// defaultWait bounds how long Kill waits for a killed tree to disappear before
// it reports the processes as not confirmed gone.
const defaultWait = 3 * time.Second

// maxFreezeRounds bounds how often FreezeTree re-reads a tree to catch
// descendants spawned while it was freezing the rest.
const maxFreezeRounds = 32

// DefaultHooks acts on the real processes of this computer.
func DefaultHooks() Hooks {
	return Hooks{
		Identities: procmem.Identities,
		Kill: func(pid int) error {
			process, err := os.FindProcess(pid)
			if err != nil {
				return err
			}
			// SIGKILL on Unix, TerminateProcess on Windows: neither can be
			// ignored, and SIGKILL also ends a stopped process.
			return process.Kill()
		},
		Freeze: Freeze,
		Resume: Resume,
		Wait:   defaultWait,
		Poll:   100 * time.Millisecond,
	}
}

// rootStartSlack absorbs the coarseness of start-time sources (Linux derives
// wall-clock start from the boot time; registry bounds are whole seconds)
// when checking a root against the latest moment it can have started.
const rootStartSlack = 2 * time.Second

// Capture returns every process at or below roots, from one Identities reading
// so tree membership and start identity describe the same processes. Roots come
// first. A root that started after its StartedBy bound took the pid of one that
// exited and is left out. A member whose identity cannot be read makes the
// capture untrustworthy.
func Capture(identities map[int]procmem.Identity, roots []ports.ProcessRoot) ([]Process, error) {
	var pending []int
	for _, root := range roots {
		identity, ok := identities[root.PID]
		if !ok {
			continue // it exited
		}
		if !root.StartedBy.IsZero() {
			if identity.StartedAt.IsZero() {
				return nil, errors.Errorf("cannot read when root process %d started", root.PID)
			}
			if identity.StartedAt.After(root.StartedBy.Add(rootStartSlack)) {
				// The root exited and another process took its pid: nothing
				// below it is ours.
				continue
			}
		}
		pending = append(pending, root.PID)
	}
	children := map[int][]int{}
	for pid, identity := range identities {
		if identity.PPID == procmem.UnknownPPID {
			// It could be one of the tree's processes, and nothing would
			// stop it: the tree cannot be trusted.
			return nil, errors.Errorf("cannot read the parent of process %d", pid)
		}
		children[identity.PPID] = append(children[identity.PPID], pid)
	}
	var tree []Process
	seen := map[int]bool{}
	for len(pending) > 0 {
		pid := pending[0]
		pending = pending[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		identity, ok := identities[pid]
		if !ok {
			continue // it exited
		}
		if !identity.Known() {
			return nil, errors.Errorf("cannot read the identity of process %d", pid)
		}
		tree = append(tree, Process{PID: pid, Start: identity.Start, StartedAt: identity.StartedAt})
		pending = append(pending, children[pid]...)
	}
	return tree, nil
}

// FreezeTree stops every process in tree and keeps re-reading until no new
// descendant appears. A process is frozen only while its current start
// identity matches the captured one, so a pid that was reused (a survivor kept
// from an earlier attempt, say) is never stopped. A round that freezes nothing
// new read the tree with every live member already stopped, so nothing can
// have spawned since. It returns the frozen tree, or an error when the tree
// cannot be trusted or does not settle.
func FreezeTree(ctx context.Context, tree []Process, hooks Hooks) ([]Process, error) {
	frozen := map[int]bool{}
	for range maxFreezeRounds {
		identities, err := hooks.Identities(ctx)
		if err != nil {
			return tree, errors.Errorf("read process identities: %w", err)
		}
		if tree, err = Extend(tree, identities); err != nil {
			return tree, err
		}
		froze := false
		for _, p := range tree {
			current, ok := identities[p.PID]
			if frozen[p.PID] || !ok || !current.Known() || current.Start != p.Start {
				continue
			}
			frozen[p.PID] = true
			froze = true
			_ = hooks.Freeze(p.PID)
		}
		if !froze {
			return tree, nil
		}
	}
	return tree, errors.New("process tree kept growing while being frozen")
}

func isSelf(p Process) bool { return p.PID == os.Getpid() }

// WithoutSelf returns tree with this process left out, changing tree in place.
func WithoutSelf(tree []Process) []Process { return slices.DeleteFunc(tree, isSelf) }

// Hold adds what tree has started since it was captured and, where processes
// can be stopped, stops all of it, so that nothing more is started while it is
// ended. It refuses a tree holding this process with ErrHoldsSelf, which an
// agent that restarted this service can do, and never stops it: a service that
// stopped itself would stay stopped. The tree returned leaves this process out,
// for the caller to resume what was stopped.
func Hold(ctx context.Context, tree []Process, hooks Hooks) ([]Process, error) {
	if len(tree) == 0 {
		return tree, nil
	}
	identities, err := hooks.Identities(ctx)
	if err != nil {
		return tree, errors.Errorf("read process identities: %w", err)
	}
	// A reading that fails part way can have added this process already.
	tree, err = Extend(tree, identities)
	if slices.ContainsFunc(tree, isSelf) {
		return WithoutSelf(tree), ErrHoldsSelf
	}
	if err != nil || hooks.Freeze == nil {
		return tree, err
	}
	// FreezeTree reads again and stops what is new in one step, so the step that
	// stops leaves this process alone too.
	self, shown, freeze := os.Getpid(), false, hooks.Freeze
	hooks.Freeze = func(pid int) error {
		if pid == self {
			shown = true
			return nil
		}
		return freeze(pid)
	}
	tree, err = FreezeTree(ctx, tree, hooks)
	if shown || slices.ContainsFunc(tree, isSelf) {
		return WithoutSelf(tree), ErrHoldsSelf
	}
	if err != nil {
		return tree, errors.Errorf("freeze process tree: %w", err)
	}
	return tree, nil
}

// ResumeTree lets the frozen processes of tree run again, those still running as
// the same process. When that cannot be read, all of them are resumed: a
// stopped process keeps its pid.
func ResumeTree(ctx context.Context, tree []Process, hooks Hooks) {
	if hooks.Resume == nil {
		return
	}
	identities, err := hooks.Identities(context.WithoutCancel(ctx))
	for _, p := range tree {
		if current, ok := identities[p.PID]; err != nil || ok && current.Start == p.Start {
			_ = hooks.Resume(p.PID)
		}
	}
}

// Extend adds every descendant of tree that identities shows. A child of a
// captured process that is still alive (same start identity) is genuine.
// Windows keeps a dead parent's pid on its children, so a child whose captured
// parent is gone counts too, if it started at or after that parent did. When
// another process has since taken the parent's pid, the child must also have
// started before that replacement, or it is the replacement's. A possible
// child whose identity or parent cannot be read makes the tree untrustworthy.
func Extend(tree []Process, identities map[int]procmem.Identity) ([]Process, error) {
	members := make(map[int]Process, len(tree))
	for _, p := range tree {
		members[p.PID] = p
	}
	for {
		added := false
		for pid, identity := range identities {
			if _, ok := members[pid]; ok {
				continue
			}
			if identity.PPID == procmem.UnknownPPID {
				return tree, errors.Errorf("cannot read the parent of process %d", pid)
			}
			parent, ok := members[identity.PPID]
			if !ok {
				continue
			}
			if !identity.Known() {
				return tree, errors.Errorf("cannot read the identity of process %d", pid)
			}
			if !childOf(parent, identity, identities) {
				continue
			}
			child := Process{PID: pid, Start: identity.Start, StartedAt: identity.StartedAt}
			members[pid] = child
			tree = append(tree, child)
			added = true
		}
		if !added {
			return tree, nil
		}
	}
}

// childOf reports whether a process naming parent's pid as its parent is
// really the captured parent's child, rather than a child of a later process
// that reused that pid.
func childOf(parent Process, child procmem.Identity, identities map[int]procmem.Identity) bool {
	parentNow, present := identities[parent.PID]
	if present && parentNow.Start == parent.Start {
		return true
	}
	if child.StartedAt.IsZero() || parent.StartedAt.IsZero() || child.StartedAt.Before(parent.StartedAt) {
		return false
	}
	if !present {
		return true
	}
	// The pid belongs to a replacement now: only a child that started before
	// the replacement existed can be the original's.
	return !parentNow.StartedAt.IsZero() && child.StartedAt.Before(parentNow.StartedAt)
}

// Merge returns previous and current without duplicates.
func Merge(previous, current []Process) []Process {
	seen := map[Process]bool{}
	var out []Process
	for _, p := range append(append([]Process{}, previous...), current...) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// Kill kills every captured process still running as the same process and
// waits for all of them to go. It returns the processes not confirmed gone:
// survivors, and any whose identity cannot be read now (never signalled, since
// they cannot be proven to be ours). A tree that holds this process at any
// reading is refused with ErrHoldsSelf and returned whole: nothing is signalled
// from that reading on.
func Kill(ctx context.Context, tree []Process, hooks Hooks) ([]Process, error) {
	if len(tree) == 0 {
		return nil, nil
	}
	deadline := time.Now().Add(hooks.Wait)
	killed := map[int]bool{}
	for {
		identities, err := hooks.Identities(ctx)
		if err != nil {
			return tree, errors.Errorf("read process identities: %w", err)
		}
		// Anything a captured process spawned before it died is ours too.
		tree, err = Extend(tree, identities)
		// Checked in the reading that signals are sent from, and before them.
		if slices.ContainsFunc(tree, isSelf) {
			return tree, ErrHoldsSelf
		}
		if err != nil {
			return tree, err
		}
		var remaining []Process
		for _, captured := range tree {
			current, ok := identities[captured.PID]
			switch {
			case !ok:
				continue // gone
			case !current.Known():
				remaining = append(remaining, captured) // unknown: neither ours to kill nor gone
				continue
			case current.Start != captured.Start:
				continue // the pid was reused: ours is gone
			}
			remaining = append(remaining, captured)
			if !killed[captured.PID] {
				killed[captured.PID] = true
				_ = hooks.Kill(captured.PID)
			}
		}
		if len(remaining) == 0 {
			return nil, nil
		}
		if !time.Now().Before(deadline) {
			return remaining, nil
		}
		timer := time.NewTimer(hooks.Poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return remaining, ctx.Err()
		case <-timer.C:
		}
	}
}
