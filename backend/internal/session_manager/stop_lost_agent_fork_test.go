package sessionmanager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// countingLauncher counts the stops, and ends the agent or leaves it.
type countingLauncher struct {
	settlingHealthCheckLauncher
	stops int
	end   func() error
}

func (c *countingLauncher) StopChatKeepingWaiting(ctx context.Context, id domain.SessionID) (func(context.Context) error, error) {
	return func(context.Context) error { return nil }, c.StopChat(ctx, id)
}

type movingLostChat struct {
	*movedChat
	lost *countingLauncher
	t    *testing.T
}

func (c *movingLostChat) StopChat(ctx context.Context, id domain.SessionID) error {
	return c.lost.StopChat(ctx, id)
}

func (c *movingLostChat) StopChatKeepingWaiting(ctx context.Context, id domain.SessionID) (func(context.Context) error, error) {
	return c.lost.StopChatKeepingWaiting(ctx, id)
}

func (c *movingLostChat) SettleLostAgent(ctx context.Context, id domain.SessionID) error {
	if len(c.queue) != 0 {
		c.t.Errorf("settled before taking queued messages: %+v", c.queue)
	}
	return c.lost.SettleLostAgent(ctx, id)
}

func TestARefusedMoveKeepsTheLostAgentsQueue(t *testing.T) {
	m, store, launcher := newMoveOfALostAgent(t, false)
	chat := &movingLostChat{movedChat: &movedChat{recordingLauncher: &recordingLauncher{}, queue: []domain.SessionTransferMessage{{Text: "waiting", SourceTurnID: "turn"}}}, lost: launcher, t: t}
	m.chat = chat
	for range 2 {
		if _, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, true); !errors.Is(err, ErrRestartRequired) {
			t.Fatalf("move = %v, want restart required", err)
		}
		if len(chat.queue) != 1 || len(store.moves) != 0 {
			t.Fatalf("queue = %+v, moves = %+v", chat.queue, store.moves)
		}
		if queue, err := m.readMovedQueue("mer-1"); err != nil || len(queue.Messages) != 0 {
			t.Fatalf("saved queue = %+v, %v", queue, err)
		}
	}
}

func TestAMoveOfAStoppedChatKeepsItsQueueAfterTheStop(t *testing.T) {
	for _, failHold := range []bool{false, true} {
		t.Run(map[bool]string{false: "hold succeeds", true: "hold fails then succeeds"}[failHold], func(t *testing.T) {
			m, _, launcher := newMoveOfALostAgent(t, true)
			chat := &movingLostChat{movedChat: &movedChat{recordingLauncher: &recordingLauncher{}, queue: []domain.SessionTransferMessage{{Text: "waiting", SourceTurnID: "turn"}}}, lost: launcher, t: t}
			m.chat = chat
			if failHold {
				chat.cancelErr = errors.New("hold failed")
				if _, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, true); !errors.Is(err, chat.cancelErr) {
					t.Fatalf("move = %v, want hold failure", err)
				}
				if len(chat.queue) != 1 || len(launcher.settled) != 0 {
					t.Fatalf("queue = %+v, settled = %+v", chat.queue, launcher.settled)
				}
				chat.cancelErr = nil
			}
			transfer, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, true)
			if err != nil || len(transfer.QueuedMessages) != 1 || transfer.QueuedMessages[0].Text != "waiting" {
				t.Fatalf("transfer = %+v, %v", transfer.QueuedMessages, err)
			}
			if launcher.stops != 1 || len(launcher.settled) != 1 {
				t.Fatalf("stops = %d, settled = %+v", launcher.stops, launcher.settled)
			}
		})
	}
}

func TestAMoveOfAStoppedChatWhileAnExitIsInProgress(t *testing.T) {
	m, _, _ := newMoveOfALostAgent(t, true)
	if err := m.beginAgentOperation(ctx, "mer-1", agentOperationExit); err != nil {
		t.Fatal(err)
	}
	defer m.endAgentOperation("mer-1", agentOperationExit)
	if _, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, true); !errors.Is(err, ErrAgentExitInProgress) {
		t.Fatalf("move = %v, want exit in progress", err)
	}
}

func TestAMoveOfANormallyExitedChat(t *testing.T) {
	m, _, launcher := newMoveOfALostAgent(t, true)
	if err := os.RemoveAll(filepath.Join(m.dataDir, "chat-hosts", "mer-1")); err != nil {
		t.Fatal(err)
	}
	chat := &movingLostChat{movedChat: &movedChat{recordingLauncher: &recordingLauncher{}}, lost: launcher, t: t}
	m.chat = chat
	if _, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, true); err != nil {
		t.Fatal(err)
	}
	if launcher.stops != 0 || len(chat.queue) != 0 {
		t.Fatalf("stops = %d, queue = %+v", launcher.stops, chat.queue)
	}
}

func TestAMoveReleasesTheExitOperationBeforeBundling(t *testing.T) {
	m, _, launcher := newMoveOfALostAgent(t, true)
	chat := &movingLostChat{movedChat: &movedChat{recordingLauncher: &recordingLauncher{}}, lost: launcher, t: t}
	m.chat = chat
	ws := m.workspace.(*moveWorkspace)
	ws.bundle = func(path string) error {
		if err := m.beginAgentOperation(ctx, "mer-1", agentOperationExit); err != nil {
			t.Errorf("exit operation still held during bundle: %v", err)
		} else {
			m.endAgentOperation("mer-1", agentOperationExit)
		}
		return writeBundle(path)
	}
	if _, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, true); err != nil {
		t.Fatal(err)
	}
}

func (l *countingLauncher) StopChat(context.Context, domain.SessionID) error {
	l.stops++
	return l.end()
}

// newMoveOfALostAgent is a stopped chat with the record of a host that runs.
func newMoveOfALostAgent(t *testing.T, ends bool) (*Manager, *moveStore, *countingLauncher) {
	t.Helper()
	m, store, _, _ := newMoveManager(t)
	rec := store.sessions["mer-1"]
	rec.Mode, rec.Activity.State, rec.Metadata.RuntimeHandleID = domain.SessionModeChat, domain.ActivityExited, ""
	store.sessions[rec.ID] = rec
	dir := filepath.Join(m.dataDir, "chat-hosts", "mer-1")
	b, err := json.Marshal(persistenthost.Descriptor{
		Version: persistenthost.ProtocolVersion, SessionID: "mer-1", Address: "127.0.0.1:1", Token: "t", PID: os.Getpid(),
	})
	if err := errors.Join(err, os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "host.json"), b, 0o600)); err != nil {
		t.Fatal(err)
	}
	launcher := &countingLauncher{end: func() error { return os.RemoveAll(dir) }}
	if !ends {
		launcher.end = func() error { return errors.New("not proven gone") }
	}
	m.chat = launcher
	return m, store, launcher
}

// Nobody can tell whether an agent that outlived its host works. A move that
// promised to wait for the turn waits for it; one that stops the turn ends it.
func TestAMoveOfAStoppedChatWhoseAgentMayRun(t *testing.T) {
	for name, tc := range map[string]struct {
		stopTurn, ends bool
		want           error
		stops, settled int
	}{
		"it waits for the turn":                    {ends: true, want: ErrTransferAgentBusy},
		"it stops the turn":                        {stopTurn: true, ends: true, stops: 1, settled: 1},
		"it stops the turn, not the agent's proof": {stopTurn: true, want: ErrRestartRequired, stops: 1},
	} {
		t.Run(name, func(t *testing.T) {
			m, store, launcher := newMoveOfALostAgent(t, tc.ends)
			if busy, err := m.MidTurnForMove(ctx, "mer-1"); err != nil || !busy {
				t.Fatalf("the move would cut nothing off: %v, %v", busy, err)
			}
			_, err := m.PrepareTransfer(ctx, "mer-1", "trfirst00", toB, tc.stopTurn)
			if !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
				t.Fatalf("the move = %v, want %v", err, tc.want)
			}
			if launcher.stops != tc.stops || len(launcher.settled) != tc.settled {
				t.Errorf("stopped %d times and closed the work of %v, want %d and %d", launcher.stops, launcher.settled, tc.stops, tc.settled)
			}
			if pending := len(store.moves) == 1; pending != (err == nil) {
				t.Errorf("after %v the session is marked as moving: %v", err, store.moves)
			}
			if got := transferLeft(t, m, "trfirst00"); got != (err == nil) {
				t.Errorf("after %v the move left files %v", err, got)
			}
		})
	}
}

// Only a stop on purpose ends the agent of a session that reads stopped.
func TestWhoMayEndTheAgentOfAStoppedChat(t *testing.T) {
	for name, tc := range map[string]struct {
		stopTurn, cancelRestart bool
		want                    error
	}{
		"a move that waits": {false, true, ErrTransferAgentBusy},
		"a quit":            {true, false, ErrAgentExited},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, launcher := newMoveOfALostAgent(t, true)
			if err := m.noteResumeAfterQuit("mer-1"); err != nil {
				t.Fatal(err)
			}
			if _, err := m.exitAgent(ctx, "mer-1", tc.stopTurn, tc.cancelRestart); !errors.Is(err, tc.want) {
				t.Fatalf("the stop = %v, want %v", err, tc.want)
			}
			if _, err := os.Stat(m.resumeAfterQuitPath("mer-1")); err != nil || launcher.stops != 0 || len(launcher.settled) != 0 {
				t.Fatalf("stopped %d times, closed the work of %v, mark %v", launcher.stops, launcher.settled, err)
			}
		})
	}
}
