package sessionmanager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

func TestArchiveKeepsAWorkerWhoseAgentWasNotStopped(t *testing.T) {
	m, st, _ := newChatManager(t, &recordingLauncher{stopErr: errors.New("chat host did not answer")})
	ws := m.workspace.(*fakeWorkspace)
	st.sessions["mer-1"] = domain.SessionRecord{
		ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Mode: domain.SessionModeChat,
		Metadata: domain.SessionMetadata{Branch: "ao/mer-1/root", WorkspacePath: "/ws/mer-1"},
	}

	if _, err := m.Kill(context.Background(), "mer-1"); err == nil {
		t.Error("archive succeeded although the agent was not stopped")
	}
	if st.sessions["mer-1"].IsTerminated || ws.destroyed != 0 {
		t.Errorf("terminated = %v, folders removed = %d, want the card and the folder kept",
			st.sessions["mer-1"].IsTerminated, ws.destroyed)
	}
}

// workerArchiveLab is a chat worker with one goal running and one waiting.
func workerArchiveLab(t *testing.T) *orchestratorRestartLab {
	t.Helper()
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	worker, _, _, err := lab.manager.Spawn(ctx, ports.SpawnConfig{
		ProjectID: chatTestProject, Kind: domain.KindWorker, RequestedMode: domain.SessionModeChat, Async: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lab.first = worker
	for _, turn := range []*string{&lab.running, &lab.queued} {
		id := fmt.Sprintf("worker goal %p", turn)
		sent, err := lab.chat.Send(ctx, worker.ID, ports.ChatUserMessage{Text: id, ClientMessageID: id, Origin: domain.MessageOriginAutomation})
		if err != nil {
			t.Fatal(err)
		}
		*turn = sent.ID
	}
	lab.requireTurn("before the archive", lab.queued, domain.TurnStateQueued, worker.ID, "")
	return lab
}

// forcedEnds stands in for the operating system: each forced end takes the next
// result.
type forcedEnds struct {
	calls   int
	results []error
}

func (f *forcedEnds) end(context.Context, string, string) error {
	f.calls++
	return f.results[f.calls-1]
}

func TestArchivingAWorkerForcesItsAgentToEnd(t *testing.T) {
	ctx := context.Background()

	t.Run("refused, then ended", func(t *testing.T) {
		lab := workerArchiveLab(t)
		ends := &forcedEnds{results: []error{persistenthost.ErrSharedHost, nil}}
		lab.manager.forceEndChat = ends.end
		lab.manager.chat = hungAgentLauncher{lab.launcher()}

		_, err := lab.manager.Kill(ctx, lab.first.ID)
		if !errors.Is(err, ErrWorkerStopUnconfirmed) || !errors.Is(err, ports.ErrChatRecoveryInconclusive) ||
			!errors.Is(err, persistenthost.ErrSharedHost) || errors.Is(err, ErrAgentStopUnconfirmed) {
			t.Fatalf("archive = %v, want the worker's own refusal", err)
		}
		lab.requireLeftAlone()

		lab.manager.chat = hungAgentLauncher{lab.launcher()}
		if _, err := lab.manager.Kill(ctx, lab.first.ID); err != nil {
			t.Fatalf("second archive: %v", err)
		}
		rec, _, err := lab.store.GetSession(ctx, lab.first.ID)
		if err != nil || !rec.IsTerminated || ends.calls != 2 {
			t.Fatalf("worker = terminated %v (%v) after %d forced ends, want archived", rec.IsTerminated, err, ends.calls)
		}
		lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
	})

	t.Run("a confirmed stop needs no force", func(t *testing.T) {
		lab := workerArchiveLab(t)
		ends := &forcedEnds{}
		lab.manager.forceEndChat = ends.end
		if _, err := lab.manager.Kill(ctx, lab.first.ID); err != nil || ends.calls != 0 {
			t.Fatalf("archive = %v with %d forced ends", err, ends.calls)
		}
	})
}

func TestArchivingATicketWorkerForcesItsAgentToEnd(t *testing.T) {
	m, _, db, rec, _, _ := ticketOwnershipFixture(t, "failed", "live", "matching")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='current-controller' WHERE id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration','current-controller') WHERE session_id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	m.chat = &failingStopChatLauncher{recordingLauncher: &recordingLauncher{}, err: errors.New("stop failed")}
	ends := &forcedEnds{results: []error{nil}}
	m.forceEndChat = ends.end

	if _, err := m.Kill(ctx, rec.ID); err != nil || ends.calls != 1 {
		t.Fatalf("archive = %v after %d forced ends, want archived after one", err, ends.calls)
	}
}

// Removing a project goes through Kill: the refused worker stays, and removing
// again ends it once its agent can be stopped.
func TestRemovingAProjectKeepsAWorkerWhoseAgentWasNotStopped(t *testing.T) {
	m, st, _ := newChatManager(t, &recordingLauncher{stopErr: errors.New("chat host did not answer")})
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Mode: domain.SessionModeChat}
	ends := &forcedEnds{results: []error{persistenthost.ErrSharedHost, nil}}
	m.forceEndChat = ends.end
	ctx := context.Background()

	if _, err := m.Kill(ctx, "mer-1"); !errors.Is(err, ErrWorkerStopUnconfirmed) || st.sessions["mer-1"].IsTerminated {
		t.Fatalf("first removal = %v, terminated %v; want it refused", err, st.sessions["mer-1"].IsTerminated)
	}
	if _, err := m.Kill(ctx, "mer-1"); err != nil || !st.sessions["mer-1"].IsTerminated {
		t.Fatalf("second removal = %v, terminated %v; want it archived", err, st.sessions["mer-1"].IsTerminated)
	}
}

// A worker that has moved off chat since still has what a forced end left.
func TestArchivingATerminalWorkerEndsWhatAForcedEndLeft(t *testing.T) {
	m, st, _ := newChatManager(t, &recordingLauncher{})
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Mode: domain.SessionModeTUI}
	m.chatLeftovers = func(string, string) bool { return true }
	m.forceEndChat = (&forcedEnds{results: []error{errors.New("still running"), nil}}).end
	ctx := context.Background()

	if _, err := m.Kill(ctx, "mer-1"); !errors.Is(err, ErrWorkerStopUnconfirmed) || st.sessions["mer-1"].IsTerminated {
		t.Fatalf("archive = %v, terminated %v; want it refused", err, st.sessions["mer-1"].IsTerminated)
	}
	if _, err := m.Kill(ctx, "mer-1"); err != nil || !st.sessions["mer-1"].IsTerminated {
		t.Fatalf("second archive = %v, terminated %v; want it archived", err, st.sessions["mer-1"].IsTerminated)
	}
}

// Deleting a session clears its chat host folder, but not the list of what may
// still run.
func TestCleaningAChatHostKeepsWhatAForcedEndLeft(t *testing.T) {
	m, _, _ := newChatManager(t, &recordingLauncher{})
	m.dataDir = t.TempDir()
	ctx := context.Background()
	if err := persistenthost.SaveLeftovers(m.dataDir, "mer-1", []proctree.Process{{PID: 4242, Start: "then"}}); err != nil {
		t.Fatal(err)
	}
	m.cleanupChatHost(ctx, "mer-1")
	if !persistenthost.HasLeftovers(m.dataDir, "mer-1") {
		t.Fatal("cleanup removed the list")
	}
	if err := persistenthost.SaveLeftovers(m.dataDir, "mer-1", nil); err != nil {
		t.Fatal(err)
	}
	m.cleanupChatHost(ctx, "mer-1")
	if _, err := os.Stat(filepath.Join(m.dataDir, "chat-hosts", "mer-1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("host folder = %v, want removed", err)
	}
}

// A subagent whose agent cannot be stopped refuses the archive of its parent,
// which keeps its waiting message and is told why in its own words.
func TestArchiveRefusesWhenASubagentCannotBeStopped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lab     func(*testing.T) *orchestratorRestartLab
		refusal error
	}{
		{"of a worker", workerArchiveLab, ErrWorkerStopUnconfirmed},
		{"of an orchestrator", newOrchestratorRestartLab, ErrAgentStopUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			lab := tc.lab(t)
			sub, err := lab.store.CreateSession(ctx, domain.SessionRecord{
				ProjectID: chatTestProject, Kind: domain.KindSubagent, ParentSessionID: lab.first.ID,
				Mode: domain.SessionModeChat, Harness: domain.HarnessClaudeCode,
			})
			if err != nil {
				t.Fatal(err)
			}
			lab.manager.chat = stopFailsFor{lab.launcher(), sub.ID}
			lab.manager.forceEndChat = (&forcedEnds{results: []error{persistenthost.ErrSharedHost}}).end

			if _, err := lab.manager.Kill(ctx, lab.first.ID); !errors.Is(err, tc.refusal) {
				t.Fatalf("archive = %v, want %v", err, tc.refusal)
			}
			lab.requireLeftAlone()
			if kept, _, err := lab.store.GetSession(ctx, sub.ID); err != nil || kept.IsTerminated {
				t.Errorf("subagent terminated = %v (%v), want it kept", kept.IsTerminated, err)
			}
		})
	}
}

type stopFailsFor struct {
	realQueueDrainLauncher
	id domain.SessionID
}

func (l stopFailsFor) StopChat(ctx context.Context, id domain.SessionID) error {
	if id == l.id {
		return errors.New("chat host did not answer")
	}
	return l.realQueueDrainLauncher.StopChat(ctx, id)
}
