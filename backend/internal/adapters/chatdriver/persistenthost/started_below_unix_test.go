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

func (l *startedLab) archiveBelow(roots ...ports.ProcessRoot) (left []Program) {
	l.t.Helper()
	stop, left, err := listStarted(context.Background(), l.chat, l.ops, roots...)
	if err != nil {
		l.t.Log(err) // why a case leaves everything
	}
	if _, err := stop(context.Background()); err != nil {
		l.t.Error(err)
	}
	return left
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

	lab.archiveBelow(ports.ProcessRoot{PID: lab.pid("pane")})

	lab.requireEnded("agent-tool", "tool-worker", "unmarked")
	lab.requireLeft("pane", "other-session", "shell-tab", "tmux", "under-tmux", "service")
}

// A root that started after the runtime last saw it is another process with its
// pid.
func TestArchiveTakesNothingBelowAReusedRootPID(t *testing.T) {
	lab := newTerminalLab(t, treeNode{Name: "pane", Children: []treeNode{program("server", thisChat)}})

	lab.archiveBelow(ports.ProcessRoot{PID: lab.pid("pane"), StartedBy: time.Now().Add(-time.Hour)})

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
	stop, _, err := listStarted(context.Background(), lab.chat, lab.ops, ports.ProcessRoot{PID: lab.pid("pane")})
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

	lab.archiveBelow(ports.ProcessRoot{PID: lab.pid("pane")})

	if len(sent) != 0 {
		t.Fatalf("signals = %v, want none", sent)
	}
	lab.requireLeft("pane", "server", "service")
}
