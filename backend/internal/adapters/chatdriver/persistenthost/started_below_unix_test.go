//go:build darwin || linux

package persistenthost

import (
	"context"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// newTerminalLab starts pane as a terminal session's pane: no chat host records
// it, only the runtime names it.
func newTerminalLab(t *testing.T, pane treeNode) *startedLab {
	t.Helper()
	lab := newStartedLab(t, idleAgent(), false)
	lab.chat.SessionID, lab.chat.DataDir = thisChat, t.TempDir()
	pane.OwnGroup, pane.Dir = true, lab.chat.Folder
	lab.start(pane)
	return lab
}

// names has the runtime name roots, as long as they run.
func (l *startedLab) names(roots ...ports.ProcessRoot) {
	l.ops.roots = func(context.Context) ([]ports.ProcessRoot, error) { return roots, nil }
}

// What is below a terminal's pane is the session's, whether or not it says so.
// The pane itself is the runtime's to end.
func TestArchiveEndsWhatIsBelowATerminalsPane(t *testing.T) {
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{
		program("agent-tool", thisChat, program("tool-worker", "")),
		program("unmarked", ""),
		program("other-session", thatChat),
		{Name: "shell-tab", Session: thisChat, ShellTab: true, OwnGroup: true},
		{Name: "tmux", Session: thisChat, Argv: []string{"tmux", "new"}, OwnGroup: true,
			Children: []treeNode{program("under-tmux", thisChat)}},
		{Name: "service", Session: thisChat, Argv: []string{"ao", "daemon"}, OwnGroup: true},
	}})

	lab.names(ports.ProcessRoot{PID: lab.pid("pane")})

	lab.archive()

	lab.requireEnded("agent-tool", "tool-worker", "unmarked")
	lab.requireLeft("pane", "other-session", "shell-tab", "tmux", "under-tmux", "service")
}

// A root that started after the runtime last saw it is another process with its
// pid.
func TestArchiveTakesNothingBelowAReusedRootPID(t *testing.T) {
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{program("server", thisChat)}})

	lab.names(ports.ProcessRoot{PID: lab.pid("pane"), StartedBy: time.Now().Add(-time.Hour)})

	lab.archive()

	lab.requireLeft("pane", "server")
}

// A tmux pane has no start bound, and its pid is free again once it exits. The
// runtime is asked for its panes after the processes are read, so one whose pid
// they give to another process is no longer named.
func TestArchiveTakesNothingBelowAPaneGoneWhenTheProcessesAreRead(t *testing.T) {
	// "pane" stands for the process that got the exited pane's pid.
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{program("server", thisChat)}})
	pid, identities := lab.pid("pane"), lab.ops.identities
	gone := false
	lab.ops.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		gone = true
		return identities(ctx)
	}
	lab.ops.roots = func(context.Context) ([]ports.ProcessRoot, error) {
		if gone {
			return nil, nil
		}
		return []ports.ProcessRoot{{PID: pid}}, nil
	}

	lab.archive()

	lab.requireLeft("pane", "server")
}

// A pane made or restarted after the processes were read can have the pid one of
// them had, and be named under it.
func TestArchiveTakesNothingBelowAPaneMadeAfterTheProcessesWereRead(t *testing.T) {
	// "pane" stands for the process that had the pid then.
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{program("server", thisChat)}})
	pid, identities := lab.pid("pane"), lab.ops.identities
	reads := 0
	lab.ops.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		all, err := identities(ctx)
		if reads++; reads > 1 {
			now := all[pid]
			now.Start += "-new-pane"
			all[pid] = now
		}
		return all, err
	}
	lab.names(ports.ProcessRoot{PID: pid})

	lab.archive()

	lab.requireLeft("pane", "server")
}

func TestArchiveNeverSignalsAReusedPIDBelowAPane(t *testing.T) {
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{
		program("reused", thisChat), program("server", thisChat),
	}})
	reused, identities := lab.pid("reused"), lab.ops.identities
	listed := false
	lab.ops.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		all, err := identities(ctx)
		if now, ok := all[reused]; ok && listed {
			now.Start += "-later"
			all[reused] = now
		}
		return all, err
	}
	lab.names(ports.ProcessRoot{PID: lab.pid("pane")})
	stop, _, err := listStarted(context.Background(), lab.chat, lab.ops)
	if err != nil {
		t.Fatal(err)
	}
	listed = true

	if _, err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}

	lab.requireEnded("server")
	lab.requireLeft("reused")
}

func TestArchiveSignalsNothingWhenThisServiceIsBelowAPane(t *testing.T) {
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{
		program("server", thisChat), program("service", thisChat),
	}})
	service := lab.pid("service")
	lab.ops.self = func() int { return service }
	var sent []syscall.Signal
	lab.ops.signal = func(_ int, sig syscall.Signal) error {
		sent = append(sent, sig)
		return nil
	}

	lab.names(ports.ProcessRoot{PID: lab.pid("pane")})

	lab.archive()

	if len(sent) != 0 {
		t.Fatalf("signals = %v, want none", sent)
	}
	lab.requireLeft("pane", "server", "service")
}
