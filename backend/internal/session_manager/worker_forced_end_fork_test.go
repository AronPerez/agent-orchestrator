package sessionmanager

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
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
		before := lab.record().Activity.State

		_, err := lab.manager.Kill(ctx, lab.first.ID)
		if !errors.Is(err, ErrWorkerStopUnconfirmed) || !errors.Is(err, ports.ErrChatRecoveryInconclusive) ||
			!errors.Is(err, persistenthost.ErrSharedHost) || errors.Is(err, ErrAgentStopUnconfirmed) {
			t.Fatalf("archive = %v, want the worker's own refusal", err)
		}
		lab.requireWorkerKept(before)

		lab.manager.chat = hungAgentLauncher{lab.launcher()}
		if _, err := lab.manager.Kill(ctx, lab.first.ID); err != nil {
			t.Fatalf("second archive: %v", err)
		}
		rec, _, err := lab.store.GetSession(ctx, lab.first.ID)
		if err != nil || !rec.IsTerminated || ends.calls != 2 {
			t.Fatalf("worker = terminated %v (%v) after %d forced ends, want archived", rec.IsTerminated, err, ends.calls)
		}
		lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, domain.TurnErrorNeverDelivered)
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

// unconfirmedStop ends the chat controller but cannot say the agent is gone.
type unconfirmedStop struct{ realQueueDrainLauncher }

func (l unconfirmedStop) StopChat(ctx context.Context, id domain.SessionID) error {
	return errors.Join(l.realQueueDrainLauncher.StopChat(ctx, id), errors.New("chat host did not answer"))
}

func (l unconfirmedStop) StopChatKeepingWaiting(ctx context.Context, id domain.SessionID) (func(context.Context) error, error) {
	closeWaiting, err := l.realQueueDrainLauncher.StopChatKeepingWaiting(ctx, id)
	return closeWaiting, errors.Join(err, errors.New("chat host did not answer"))
}

// ticketWorkerLab is workerArchiveLab with the worker started for a ticket.
func ticketWorkerLab(t *testing.T) *orchestratorRestartLab {
	t.Helper()
	ctx := context.Background()
	lab := workerArchiveLab(t)
	rec, _, err := lab.store.GetSession(ctx, lab.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(lab.manager.dataDir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET issue_id='github:acme/mer#1' WHERE id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO tracker_intake_handled (project_id,issue_id,session_id,state,recorded_at,recovery_state)
		VALUES (?,'github:acme/mer#1',?,'handled',?,json_object('failed','interrupted','controllerPossible',json('true'),
		'controllerGeneration',?,'workspacePath',?,'workspaceRepoPath',?,'branch',?))`,
		rec.ProjectID, rec.ID, time.Now(), rec.Metadata.ControllerGeneration,
		rec.Metadata.WorkspacePath, rec.Metadata.WorkspaceRepoPath, rec.Metadata.Branch); err != nil {
		t.Fatal(err)
	}
	if _, tracked, err := lab.manager.checkTicketOwnership(ctx, rec.ID, ticketStop); err != nil || !tracked {
		t.Fatalf("not a ticket worker: tracked = %v (%v)", tracked, err)
	}
	return lab
}

// A ticket's worker is stopped while its controller is still current. A refusal
// keeps its waiting message all the same; an archive closes it like any other.
func TestArchivingATicketWorkerKeepsItsWaitingMessageOnlyWhenRefused(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		chat  func(*orchestratorRestartLab) ChatLauncher
		ends  []error
		state domain.TurnState
	}{
		{"refused", func(l *orchestratorRestartLab) ChatLauncher { return unconfirmedStop{l.launcher()} },
			[]error{persistenthost.ErrSharedHost}, domain.TurnStateQueued},
		{"forced to end", func(l *orchestratorRestartLab) ChatLauncher { return unconfirmedStop{l.launcher()} },
			[]error{nil}, domain.TurnStateFailed},
		{"stopped", func(l *orchestratorRestartLab) ChatLauncher { return l.launcher() },
			nil, domain.TurnStateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := ticketWorkerLab(t)
			lab.manager.chat = tc.chat(lab)
			ends := &forcedEnds{results: tc.ends}
			lab.manager.forceEndChat = ends.end
			refused := tc.state == domain.TurnStateQueued

			_, err := lab.manager.Kill(ctx, lab.first.ID)
			if refused != errors.Is(err, ErrWorkerStopUnconfirmed) || (!refused && err != nil) || ends.calls != len(tc.ends) {
				t.Fatalf("archive = %v after %d forced ends", err, ends.calls)
			}
			message := ""
			if !refused {
				message = domain.TurnErrorNeverDelivered
			}
			lab.requireTurn(tc.name, lab.queued, tc.state, lab.first.ID, message)
			if rec, _, err := lab.store.GetSession(ctx, lab.first.ID); err != nil || rec.IsTerminated == refused {
				t.Fatalf("worker terminated = %v (%v)", rec.IsTerminated, err)
			}
		})
	}

	// No controller is left for the second try, which must close it all the same.
	t.Run("refused and then archived", func(t *testing.T) {
		lab := ticketWorkerLab(t)
		lab.manager.chat = unconfirmedStop{lab.launcher()}
		lab.manager.forceEndChat = (&forcedEnds{results: []error{persistenthost.ErrSharedHost}}).end
		if _, err := lab.manager.Kill(ctx, lab.first.ID); !errors.Is(err, ErrWorkerStopUnconfirmed) {
			t.Fatalf("first archive = %v, want it refused", err)
		}
		lab.manager.chat = lab.launcher()
		if _, err := lab.manager.Kill(ctx, lab.first.ID); err != nil {
			t.Fatalf("second archive: %v", err)
		}
		lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, domain.TurnErrorNeverDelivered)
	})

	t.Run("an ordinary stop closes it", func(t *testing.T) {
		lab := workerArchiveLab(t)
		if err := lab.chat.Stop(ctx, lab.first.ID); err != nil {
			t.Fatal(err)
		}
		lab.requireTurn("stopped", lab.queued, domain.TurnStateFailed, lab.first.ID, domain.TurnErrorNeverDelivered)
	})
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

func TestCleaningAChatHostPreservesFilesWhenOwnershipIsUnknown(t *testing.T) {
	m, _, _ := newChatManager(t, &recordingLauncher{})
	m.dataDir = t.TempDir()
	dir := filepath.Join(m.dataDir, "chat-hosts", "mer-1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"host.lock", "acp-prompt.journal", "background-tasks.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m.cleanupChatHost(t.Context(), "mer-1")
	for _, name := range []string{"host.lock", "acp-prompt.journal", "background-tasks.json"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != "fixture" {
			t.Errorf("protected %s: %q, %v", name, b, err)
		}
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

func (l *orchestratorRestartLab) record() domain.SessionRecord {
	l.t.Helper()
	rec, _, err := l.store.GetSession(context.Background(), l.first.ID)
	if err != nil {
		l.t.Fatal(err)
	}
	return rec
}

// report is what the worker's controller of that generation says it is doing.
func (l *orchestratorRestartLab) report(state domain.ActivityState, generation string) {
	l.t.Helper()
	if err := l.manager.lcm.ApplyActivitySignal(context.Background(), l.first.ID, ports.ActivitySignal{
		Valid: true, State: state, ControllerGeneration: generation, Timestamp: time.Now(),
	}); err != nil {
		l.t.Fatal(err)
	}
}

// requireWorkerKept checks that a refused archive left the worker, its folder and
// its waiting message, with the card reading want.
func (l *orchestratorRestartLab) requireWorkerKept(want domain.ActivityState) {
	l.t.Helper()
	if rec := l.record(); rec.IsTerminated || rec.Activity.State != want {
		l.t.Errorf("worker = terminated %v, %s, want kept and %s", rec.IsTerminated, rec.Activity.State, want)
	}
	if ws := l.manager.workspace.(*fakeWorkspace); ws.destroyed != 0 {
		l.t.Errorf("worktree removed %d times", ws.destroyed)
	}
	l.requireTurn("refused", l.running, domain.TurnStateFailed, l.first.ID, restartedTurnError)
	l.requireTurn("refused", l.queued, domain.TurnStateQueued, l.first.ID, "")
}

// askPerson leaves an approval and a question open in the worker's chat.
func (l *orchestratorRestartLab) askPerson() {
	l.t.Helper()
	ctx := context.Background()
	conversation, err := l.store.ConversationForSession(ctx, l.first.ID)
	if err != nil {
		l.t.Fatal(err)
	}
	turn, err := l.store.TurnByID(ctx, l.running)
	if err != nil {
		l.t.Fatal(err)
	}
	for id, kind := range map[string]domain.ActivityKind{
		"worker-approval": domain.ActivityKindApproval, "worker-question": domain.ActivityKindUserInput,
	} {
		if err := l.store.UpsertActivity(ctx, conversation.ID, turn.ProviderTurnID, domain.ConversationActivity{
			ID: id, ProviderItemID: id, Kind: kind, Status: domain.ActivityStatusPending, Summary: "may I?",
		}, time.Now()); err != nil {
			l.t.Fatal(err)
		}
	}
	if pending, err := l.store.PendingInteractions(ctx, l.first.ID); err != nil || len(pending) != 2 {
		l.t.Fatalf("open requests = %v (%v), want two", pending, err)
	}
}

// refuseArchive asks to archive a worker whose agent can be neither stopped nor
// forced to end.
func (l *orchestratorRestartLab) refuseArchive() {
	l.t.Helper()
	l.manager.chat = unconfirmedStop{l.launcher()}
	l.manager.forceEndChat = (&forcedEnds{results: []error{persistenthost.ErrSharedHost}}).end
	if _, err := l.manager.Kill(context.Background(), l.first.ID); !errors.Is(err, ErrWorkerStopUnconfirmed) {
		l.t.Fatalf("archive = %v, want it refused", err)
	}
	l.manager.chat = l.launcher()
}

var workerLabs = map[string]func(*testing.T) *orchestratorRestartLab{
	"worker": workerArchiveLab, "ticket worker": ticketWorkerLab,
}

// A refused worker's card reads what it read before. One that was waiting for a
// person reads idle: nothing it asked can be answered any more.
func TestARefusedArchiveLeavesTheCardAsItWas(t *testing.T) {
	ctx := context.Background()
	for name, newLab := range workerLabs {
		for before, want := range map[domain.ActivityState]domain.ActivityState{
			domain.ActivityActive:       domain.ActivityActive,
			domain.ActivityIdle:         domain.ActivityIdle,
			domain.ActivityWaitingInput: domain.ActivityIdle,
			domain.ActivityBlocked:      domain.ActivityIdle,
		} {
			t.Run(name+" "+string(before), func(t *testing.T) {
				lab := newLab(t)
				lab.askPerson()
				lab.report(before, lab.record().Metadata.ControllerGeneration)
				if got := lab.record().Activity.State; got != before {
					t.Fatalf("card before the archive = %s, want %s", got, before)
				}

				lab.refuseArchive()

				lab.requireWorkerKept(want)
				if pending, err := lab.store.PendingInteractions(ctx, lab.first.ID); err != nil || len(pending) != 0 {
					t.Errorf("open requests after the refusal = %v (%v), want none", pending, err)
				}
			})
		}
	}
}

// hostGone is a restart that finds no chat host to reattach.
type hostGone struct{ realQueueDrainLauncher }

func (hostGone) StartChat(context.Context, ChatStart) (ChatStarted, error) {
	return ChatStarted{}, ports.ErrChatHostNotRunning
}

// The card keeps its state, not the old agent its voice: that controller is no
// longer heard, and the worker can still be found stopped, resumed or sent to.
func TestARefusedWorkerIsStillWatchedAndResumable(t *testing.T) {
	ctx := context.Background()
	for name, newLab := range workerLabs {
		t.Run(name+": the restart check finds its host gone", func(t *testing.T) {
			lab := newLab(t)
			lab.refuseArchive()
			lab.manager.chat = hostGone{lab.launcher()}
			if err := lab.manager.checkSessionHealth(ctx, lab.record()); err != nil {
				t.Fatal(err)
			}
			if got := lab.record().Activity.State; got != domain.ActivityExited {
				t.Fatalf("card = %s, want exited", got)
			}
			lab.requireTurn("host gone", lab.queued, domain.TurnStateQueued, lab.first.ID, "")
		})
		t.Run(name+": resume brings up a new controller", func(t *testing.T) {
			lab := newLab(t)
			lab.refuseArchive()
			_, err := lab.chat.Send(ctx, lab.first.ID, ports.ChatUserMessage{Text: "more", ClientMessageID: "more", Origin: domain.MessageOriginHuman})
			if !errors.Is(err, chatsvc.ErrNoController) {
				t.Fatalf("send = %v, want it rejected", err)
			}
			lab.requireTurn("rejected send", lab.queued, domain.TurnStateQueued, lab.first.ID, "")
			// An interrupted ticket's worker is never resumed, refused or not.
			if name == "ticket worker" {
				if _, err := lab.manager.ResumeAgentWithMode(ctx, lab.first.ID); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
					t.Fatalf("resume = %v, want it refused", err)
				}
				return
			}
			// The fake numbers its threads, so this one is the worker's again.
			lab.agents = lab.agents[:len(lab.agents)-1]
			if _, err := lab.manager.ResumeAgentWithMode(ctx, lab.first.ID); err != nil {
				t.Fatal(err)
			}
			if !lab.chat.HasLiveChatController(lab.first.ID) {
				t.Fatal("no controller after resume")
			}
		})
	}
	t.Run("the old controller is not heard", func(t *testing.T) {
		lab := workerArchiveLab(t)
		old := lab.record().Metadata.ControllerGeneration
		lab.refuseArchive()
		before := lab.record().Activity.State
		lab.report(domain.ActivityWaitingInput, old)
		if got := lab.record().Activity.State; got != before {
			t.Fatalf("card = %s after the old controller spoke, want %s", got, before)
		}
	})
}

// A stop that was confirmed reads exited even if the archive then fails.
func TestAStoppedWorkerReadsExitedWhenTheArchiveThenFails(t *testing.T) {
	lab := workerArchiveLab(t)
	lab.manager.store = &brokenArchiveStore{Store: lab.store, dropFails: true}
	if _, err := lab.manager.Kill(context.Background(), lab.first.ID); err == nil {
		t.Fatal("the archive passed")
	}
	if rec := lab.record(); rec.IsTerminated || rec.Activity.State != domain.ActivityExited {
		t.Fatalf("worker = terminated %v, %s, want live and exited", rec.IsTerminated, rec.Activity.State)
	}
}

// A refused forced end says why in the service log, once, and names no file.
func TestARefusedForcedEndIsLogged(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal error
		reason  string
	}{
		"a fixed reason": {persistenthost.ErrSharedHost, "chat host: other chats use this agent process"},
		"a file error": {
			errors.Errorf("read the record: %w", &os.PathError{Op: "open", Path: "/Users/Sample Person/.ao/data/host.json", Err: os.ErrPermission}),
			"read the record: open [path]: permission denied",
		},
		"a Windows file error": {
			&os.PathError{Op: "open", Path: `C:\Users\Sample Person\.ao\data\host.json`, Err: os.ErrPermission},
			"open [path]: permission denied",
		},
		"an error naming two files": {
			&os.LinkError{Op: "rename", Old: "/home/sample/host.tmp", New: "/home/sample/host.json", Err: os.ErrPermission},
			"rename [path]: permission denied",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _ := newChatManager(t, &recordingLauncher{stopErr: errors.New("chat host did not answer")})
			st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Mode: domain.SessionModeChat}
			var logs bytes.Buffer
			m.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			m.forceEndChat = (&forcedEnds{results: []error{tc.refusal, nil}}).end
			ctx := context.Background()

			if _, err := m.Kill(ctx, "mer-1"); !errors.Is(err, ErrWorkerStopUnconfirmed) {
				t.Fatalf("first archive = %v, want it refused", err)
			}
			// The second is not refused, so it adds no line.
			if _, err := m.Kill(ctx, "mer-1"); err != nil {
				t.Fatalf("second archive: %v", err)
			}

			var lines []map[string]any
			for _, raw := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
				line := map[string]any{}
				if err := json.Unmarshal(raw, &line); err != nil {
					t.Fatal(err)
				}
				if line["msg"] == "forced end of a chat agent was refused" {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["sessionID"] != "mer-1" || lines[0]["reason"] != tc.reason {
				t.Fatalf("refusal lines = %v, want one warning for mer-1 with reason %q", lines, tc.reason)
			}
		})
	}
}
