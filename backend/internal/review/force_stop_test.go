package review

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// rootedRuntime is fakeRuntime plus the process-root capability the force
// stop needs to capture the reviewer's tree.
type rootedRuntime struct {
	*fakeRuntime
	roots   []int
	rootErr error
}

func (r *rootedRuntime) ProcessRootPIDs(context.Context, ports.RuntimeHandle) ([]int, error) {
	return r.roots, r.rootErr
}

// scriptedTable is a process table that changes as processes are killed.
type scriptedTable struct {
	mu        sync.Mutex
	processes map[int]procmem.Process
	// started is each process's start time; it survives exec and differs
	// for a reused pid.
	started map[int]string
	// startedAt is each process's wall-clock start, for root start bounds.
	startedAt map[int]time.Time
	killed    []int
	frozen    []int
	resumed   []int
}

func newScriptedTable(lines ...string) *scriptedTable {
	t := &scriptedTable{processes: map[int]procmem.Process{}, started: map[int]string{}, startedAt: map[int]time.Time{}}
	table, err := procmem.Parse(strings.Join(lines, "\n"))
	if err != nil {
		panic(err)
	}
	for _, p := range table.All() {
		t.processes[p.PID] = p
		t.started[p.PID] = "boot+" + strconv.Itoa(p.PID)
	}
	return t
}

// identities is one consistent reading of the table: each pid's parent and
// start identity together.
func (t *scriptedTable) identities(context.Context) (map[int]procmem.Identity, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[int]procmem.Identity{}
	for pid, p := range t.processes {
		out[pid] = procmem.Identity{PPID: p.PPID, Start: t.started[pid], StartedAt: t.startedAt[pid]}
	}
	return out, nil
}

func (t *scriptedTable) freeze(pid int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.frozen = append(t.frozen, pid)
	return nil
}

func (t *scriptedTable) resume(pid int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resumed = append(t.resumed, pid)
	return nil
}

func (t *scriptedTable) kill(pid int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.killed = append(t.killed, pid)
	delete(t.processes, pid)
	return nil
}

func forceStopLauncher(rt reviewerRuntime, table *scriptedTable) *agentLauncher {
	return &agentLauncher{runtime: rt, forceStop: forceStopHooks{identities: table.identities, kill: table.kill, wait: 50 * time.Millisecond, poll: 5 * time.Millisecond}}
}

// A pid reused by an unrelated process after the agent exited is never killed.
func TestForceStopLeavesAReusedPidAlone(t *testing.T) {
	table := newScriptedTable(
		"44487 1 100 0:00 ao pty-host",
		"44493 44487 100 0:00 claude --review",
	)
	rt := &rootedRuntime{fakeRuntime: &fakeRuntime{}, roots: []int{44487}}
	l := forceStopLauncher(rt, table)
	reads := 0
	l.forceStop.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		reads++
		if reads == 2 {
			// After the capture the agent exits and another process takes its
			// pid: same pid and even the same command, but a new start.
			table.mu.Lock()
			table.processes[44493] = procmem.Process{PID: 44493, PPID: 1, Command: "claude --review"}
			table.started[44493] = "later"
			table.mu.Unlock()
		}
		return table.identities(ctx)
	}
	stopped, err := l.ForceStop(context.Background(), "review-mer-1")
	if err != nil || !stopped {
		t.Fatalf("ForceStop = %v, %v; want confirmed", stopped, err)
	}
	for _, pid := range table.killed {
		if pid == 44493 {
			t.Fatalf("killed the process that reused pid 44493: killed=%v", table.killed)
		}
	}
}

// boundedRuntime reports its root with the latest moment that root can have
// started, as the ConPTY runtime does from its spawn and registration times.
type boundedRuntime struct {
	*fakeRuntime
	roots []ports.ProcessRoot
}

func (r *boundedRuntime) BoundedProcessRoots(context.Context, ports.RuntimeHandle) ([]ports.ProcessRoot, error) {
	return r.roots, nil
}

// A runtime can still report a root pid after its host exited, and another
// process may hold that pid now. That process started after the host's start
// bound, so neither it nor anything below it is the reviewer's: nothing is
// killed.
func TestForceStopNeverWalksDownFromAReusedRootPid(t *testing.T) {
	table := newScriptedTable(
		"44487 1 100 0:00 someone-elses-server",
		"44493 44487 100 0:00 someone-elses-worker",
	)
	hostStartedBy := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	table.startedAt[44487] = hostStartedBy.Add(10 * time.Minute)
	table.startedAt[44493] = hostStartedBy.Add(10 * time.Minute)
	rt := &boundedRuntime{fakeRuntime: &fakeRuntime{}, roots: []ports.ProcessRoot{{PID: 44487, StartedBy: hostStartedBy}}}
	stopped, err := forceStopLauncher(rt, table).ForceStop(context.Background(), "review-mer-1")
	if err != nil || !stopped {
		t.Fatalf("ForceStop = %v, %v; want confirmed with nothing of the reviewer's left", stopped, err)
	}
	if len(table.killed) != 0 {
		t.Fatalf("killed unrelated processes %v that took the dead host's pid", table.killed)
	}
}

// A survivor kept from an earlier attempt can exit and have its pid reused
// before the retry. The replacement and the children it starts are not the
// reviewer's: none is frozen or killed. A child the original left behind
// (Windows keeps the dead parent's pid on it) is still killed.
func TestForceStopRetryLeavesAReusedSurvivorPidAndItsChildrenAlone(t *testing.T) {
	table := newScriptedTable(
		"500 1 100 0:00 someone-elses-server",
		"501 500 100 0:00 someone-elses-worker",
		"502 500 100 0:00 claude-tool",
	)
	original := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	table.startedAt[500] = original.Add(100 * time.Second)
	table.startedAt[501] = original.Add(101 * time.Second)
	table.startedAt[502] = original.Add(50 * time.Second)
	l := forceStopLauncher(&rootedRuntime{fakeRuntime: &fakeRuntime{}}, table)
	l.forceStop.freeze = table.freeze
	l.stops.keep("review-mer-1", []capturedProcess{{PID: 500, Start: "reviewer", StartedAt: original}})

	stopped, err := l.ForceStop(context.Background(), "review-mer-1")
	if err != nil || !stopped {
		t.Fatalf("ForceStop = %v, %v; want confirmed", stopped, err)
	}
	for _, pid := range append(append([]int{}, table.frozen...), table.killed...) {
		if pid == 500 || pid == 501 {
			t.Fatalf("signalled unrelated process %d: frozen=%v killed=%v", pid, table.frozen, table.killed)
		}
	}
	if len(table.killed) != 1 || table.killed[0] != 502 {
		t.Fatalf("killed = %v, want only the reviewer's orphan 502", table.killed)
	}
}

// reviewerOverService is a made-up table in which this service runs under the
// reviewer's agent, as it does once that agent has restarted it. Every signal
// is only recorded.
func reviewerOverService(canStop bool) (*agentLauncher, *fakeRuntime, *scriptedTable) {
	table := newScriptedTable(
		"9000001 1 100 0:00 ao pty-host",
		"9000002 9000001 100 0:00 claude --review",
	)
	table.processes[os.Getpid()] = procmem.Process{PID: os.Getpid(), PPID: 9000002}
	table.started[os.Getpid()] = "service"
	rt := &rootedRuntime{fakeRuntime: &fakeRuntime{}, roots: []int{9000001}}
	l := forceStopLauncher(rt, table)
	if canStop {
		l.forceStop.freeze, l.forceStop.resume = table.freeze, table.resume
	}
	return l, rt.fakeRuntime, table
}

// A service that stopped itself would stay stopped, so a tree holding it is
// refused before anything is signalled, and the reviewer's runtime is left up.
func TestForceStopRefusesAReviewerThatHoldsThisService(t *testing.T) {
	for name, canStop := range map[string]bool{"processes can be stopped": true, "they cannot": false} {
		t.Run(name, func(t *testing.T) {
			l, rt, table := reviewerOverService(canStop)
			stopped, err := l.ForceStop(context.Background(), "review-mer-1")
			if stopped || !errors.Is(err, proctree.ErrHoldsSelf) {
				t.Fatalf("ForceStop = %v, %v; want a refusal", stopped, err)
			}
			if len(table.frozen) != 0 || len(table.killed) != 0 || rt.destroyed != "" {
				t.Fatalf("stopped %v, killed %v, tore down %q; want nothing touched", table.frozen, table.killed, rt.destroyed)
			}
		})
	}
}

// The tree is read again while it is being stopped, and this service can show
// up in one of those readings. What was stopped by then runs again.
func TestForceStopResumesWhenThisServiceShowsUpWhileStopping(t *testing.T) {
	l, rt, table := reviewerOverService(true)
	l.forceStop.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		identities, err := table.identities(ctx)
		if len(table.frozen) == 0 {
			delete(identities, os.Getpid())
		}
		return identities, err
	}
	stopped, err := l.ForceStop(context.Background(), "review-mer-1")
	if stopped || !errors.Is(err, proctree.ErrHoldsSelf) {
		t.Fatalf("ForceStop = %v, %v; want a refusal", stopped, err)
	}
	if slices.Contains(table.frozen, os.Getpid()) || len(table.killed) != 0 || rt.destroyed != "" {
		t.Fatalf("stopped %v, killed %v, tore down %q; want this process left alone and nothing ended", table.frozen, table.killed, rt.destroyed)
	}
	slices.Sort(table.frozen)
	slices.Sort(table.resumed)
	if len(table.frozen) == 0 || !slices.Equal(table.resumed, table.frozen) {
		t.Fatalf("stopped %v, resumed %v; want everything stopped to run again", table.frozen, table.resumed)
	}
}

// This service can show up only at the kill's reading: always possible where
// nothing can be stopped, and elsewhere if stopping failed. Nothing is killed,
// the runtime that may hold it stays up, and what was stopped runs again.
func TestForceStopKillsNothingWhenThisServiceShowsUpAtTheKill(t *testing.T) {
	for name, tc := range map[string]struct {
		canStop bool
		// before is how many readings come ahead of the kill's.
		before int
	}{
		"they cannot be stopped":   {before: 2},
		"processes can be stopped": {canStop: true, before: 4},
	} {
		t.Run(name, func(t *testing.T) {
			l, rt, table := reviewerOverService(tc.canStop)
			readings := 0
			l.forceStop.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
				identities, err := table.identities(ctx)
				if readings++; readings <= tc.before {
					delete(identities, os.Getpid())
				}
				return identities, err
			}
			stopped, err := l.ForceStop(context.Background(), "review-mer-1")
			if stopped || !errors.Is(err, proctree.ErrHoldsSelf) {
				t.Fatalf("ForceStop = %v, %v; want a refusal", stopped, err)
			}
			if len(table.killed) != 0 || rt.destroyed != "" {
				t.Fatalf("killed %v, tore down %q; want nothing ended", table.killed, rt.destroyed)
			}
			slices.Sort(table.frozen)
			slices.Sort(table.resumed)
			if tc.canStop == (len(table.frozen) == 0) || !slices.Equal(table.frozen, table.resumed) {
				t.Fatalf("stopped %v, resumed %v; want whatever was stopped running again", table.frozen, table.resumed)
			}
			var kept []int
			for _, p := range l.stops.take("review-mer-1") {
				kept = append(kept, p.PID)
			}
			slices.Sort(kept)
			if !slices.Equal(kept, []int{9000001, 9000002}) {
				t.Fatalf("kept %v for the next try, want the reviewer's two", kept)
			}
		})
	}
}

// A kill that could not read the processes cannot tell whether this service is
// one of them, so the runtime stays up for a later pass.
func TestForceStopKeepsTheRuntimeWhenTheKillCannotReadTheProcesses(t *testing.T) {
	for name, tc := range map[string]struct {
		canStop bool
		// before is how many readings come ahead of the kill's.
		before int
		spoil  func(map[int]procmem.Identity) (map[int]procmem.Identity, error)
	}{
		// The reading ends at the unreadable process, before it reaches this one.
		"an unreadable process hides this service": {before: 2, spoil: func(identities map[int]procmem.Identity) (map[int]procmem.Identity, error) {
			identities[9000003] = procmem.Identity{PPID: 9000001}
			identities[os.Getpid()] = procmem.Identity{PPID: 9000003, Start: "service"}
			return identities, nil
		}},
		"the reading fails": {canStop: true, before: 4, spoil: func(map[int]procmem.Identity) (map[int]procmem.Identity, error) {
			return nil, errors.New("no reading")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l, rt, table := reviewerOverService(tc.canStop)
			readings := 0
			l.forceStop.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
				identities, err := table.identities(ctx)
				delete(identities, os.Getpid())
				if readings++; readings > tc.before {
					return tc.spoil(identities)
				}
				return identities, err
			}
			stopped, err := l.ForceStop(context.Background(), "review-mer-1")
			if stopped || err == nil {
				t.Fatalf("ForceStop = %v, %v; want it not confirmed", stopped, err)
			}
			if len(table.killed) != 0 || rt.destroyed != "" {
				t.Fatalf("killed %v, tore down %q; want nothing ended", table.killed, rt.destroyed)
			}
			if kept := l.stops.take("review-mer-1"); len(kept) != 2 {
				t.Fatalf("kept %v for the next try, want the reviewer's two", kept)
			}
		})
	}
}

// Processes that outlive a kill that could read them were all seen, so the
// runtime is still torn down.
func TestForceStopTearsDownTheRuntimeWhenProcessesOutliveTheKill(t *testing.T) {
	l, rt, table := reviewerOverService(false)
	l.forceStop.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		identities, err := table.identities(ctx)
		delete(identities, os.Getpid())
		return identities, err
	}
	l.forceStop.kill = func(int) error { return nil }
	stopped, err := l.ForceStop(context.Background(), "review-mer-1")
	if stopped || err == nil || rt.destroyed != "review-mer-1" {
		t.Fatalf("ForceStop = %v, %v, tore down %q; want it not confirmed and the runtime gone", stopped, err, rt.destroyed)
	}
}

// Processes kept from an earlier attempt are killed without a fresh capture, so
// they are checked for this service too.
func TestKeptSurvivorsHoldingThisServiceAreNotSignalled(t *testing.T) {
	stops := map[string]func(*agentLauncher) (bool, error){
		"the capture fails": func(l *agentLauncher) (bool, error) {
			l.runtime.(*rootedRuntime).rootErr = errors.New("no roots")
			return l.ForceStop(context.Background(), "review-mer-1")
		},
		"only survivors are stopped": func(l *agentLauncher) (bool, error) {
			return l.StopSurvivors(context.Background(), "review-mer-1")
		},
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			l, rt, table := reviewerOverService(true)
			l.stops.keep("review-mer-1", []capturedProcess{{PID: 9000002, Start: "boot+9000002"}})
			stopped, err := stop(l)
			if stopped || !errors.Is(err, proctree.ErrHoldsSelf) {
				t.Fatalf("stop = %v, %v; want a refusal", stopped, err)
			}
			if len(table.frozen) != 0 || len(table.killed) != 0 || rt.destroyed != "" {
				t.Fatalf("stopped %v, killed %v, tore down %q; want nothing touched", table.frozen, table.killed, rt.destroyed)
			}
			if kept := l.stops.take("review-mer-1"); len(kept) != 1 || kept[0].PID != 9000002 {
				t.Fatalf("kept %v, want the earlier survivor still listed", kept)
			}
		})
	}
}
