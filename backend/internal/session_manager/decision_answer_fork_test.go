package sessionmanager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	browsersvc "github.com/aoagents/agent-orchestrator/backend/internal/service/browser"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// heldSwitchChat pauses an account switch between the stopped source and the
// started target, when the session reads as exited and has no controller.
type heldSwitchChat struct {
	*transitionChat
	store            *transitionStore
	started, release chan struct{}
	immediate        []ports.ChatUserMessage
}

func (c *heldSwitchChat) StopChat(ctx context.Context, id domain.SessionID) error {
	// The real controller reports "exited" when it stops.
	rec := c.store.sessions[id]
	rec.Activity.State = domain.ActivityExited
	c.store.sessions[id] = rec
	return c.transitionChat.StopChat(ctx, id)
}

func (c *heldSwitchChat) StartChat(ctx context.Context, cfg ChatStart) (ChatStarted, error) {
	close(c.started)
	<-c.release
	return c.transitionChat.StartChat(ctx, cfg)
}

func (c *heldSwitchChat) SendIfIdle(_ context.Context, _ domain.SessionID, msg ports.ChatUserMessage) (bool, error) {
	c.immediate = append(c.immediate, msg)
	return true, nil
}

func TestDeliverDecisionAnswerIsRetriedAcrossAnAccountSwitch(t *testing.T) {
	ctx := context.Background()
	manager, store, _, base, _, _ := newAccountTransitionManager(t, domain.SessionModeChat)
	chat := &heldSwitchChat{transitionChat: base, store: store, started: make(chan struct{}), release: make(chan struct{})}
	manager.chat = chat
	transition, err := manager.StartAccountTransition(ctx, "session-1", "acct-b", domain.SessionInterfaceTransitionInterrupt)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-chat.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the switch never started its target")
	}

	during := manager.DeliverDecisionAnswer(ctx, "session-1", "Approved", "dent-1", time.Now())
	store.mu.Lock()
	queued := len(store.messages[transition.ID])
	store.mu.Unlock()
	close(chat.release)
	settled := awaitTransition(t, store, transition.ID)

	if !errors.Is(during, ErrOperationInProgress) || errors.Is(during, ErrAgentExited) {
		t.Errorf("answer during the switch = %v, want the retryable ErrOperationInProgress", during)
	}
	// Queued, a Stop could cancel an approval the ledger already recorded as sent.
	if queued != 0 || len(chat.immediate) != 0 {
		t.Errorf("answer during the switch was queued %d times and sent %d times, want neither", queued, len(chat.immediate))
	}
	if settled.Phase != domain.SessionInterfaceTransitionCompleted {
		t.Fatalf("switch settled as %s %s: %s", settled.Phase, settled.ErrorCode, settled.ErrorDetail)
	}
	if err := manager.DeliverDecisionAnswer(ctx, "session-1", "Approved", "dent-1", time.Now()); err != nil {
		t.Fatalf("answer after the switch = %v", err)
	}
	if len(chat.immediate) != 1 || chat.immediate[0].ClientMessageID != "decision:dent-1" {
		t.Fatalf("messages after the switch = %+v, want the answer once", chat.immediate)
	}
}

func TestDeliverDecisionAnswerToAnExitedSessionDependsOnTheOperationInProgress(t *testing.T) {
	for operation, want := range map[agentOperationKind]error{
		"":                              ErrAgentExited,
		agentOperationResume:            ErrResumeInProgress,
		agentOperationProviderSwitch:    ErrOperationInProgress,
		agentOperationInterfaceRecovery: ErrOperationInProgress,
		agentOperationReconcile:         ErrOperationInProgress,
		agentOperationRestore:           ErrOperationInProgress,
		agentOperationHibernate:         ErrOperationInProgress,
		agentOperationKill:              ErrOperationInProgress,
	} {
		t.Run("operation="+string(operation), func(t *testing.T) {
			launcher := &recordingLauncher{}
			manager, store, _ := newChatManager(t, launcher)
			rec := domain.SessionRecord{
				ID: "mer-chat", ProjectID: chatTestProject, Mode: domain.SessionModeChat,
				Activity: domain.Activity{State: domain.ActivityExited},
			}
			store.sessions[rec.ID] = rec
			if operation != "" {
				if err := manager.beginAgentOperation(context.Background(), rec.ID, operation); err != nil {
					t.Fatal(err)
				}
			}
			err := manager.DeliverDecisionAnswer(context.Background(), rec.ID, "Approved", "dent-1", time.Now())
			if !errors.Is(err, want) || errors.Is(err, ErrAgentExited) != errors.Is(want, ErrAgentExited) {
				t.Fatalf("DeliverDecisionAnswer() = %v, want %v", err, want)
			}
			if len(launcher.idleMessages) != 0 || len(launcher.relayed) != 0 {
				t.Fatalf("an exited session was sent the answer: %+v %v", launcher.idleMessages, launcher.relayed)
			}
		})
	}
}

// Delivery asks whether an exited orchestrator is gone by sending to it again,
// possibly in other words than its chat holds. A crash must be refused before
// the words are compared, or the answer stays held.
func TestDeliverDecisionAnswerToACrashedOrchestratorIgnoresTheWordsItsChatHolds(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dataDir)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{
		ID: string(chatTestProject), Path: dataDir, Config: testRoleAgents(), RegisteredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	agent := newIntegrationChatConversation("provider-thread")
	records := lifecycle.New(st, nil)
	var nextID atomic.Int64
	chat := chatsvc.New(chatsvc.Options{
		Store: st, Sessions: st, Activity: records,
		Drivers: integrationChatRegistry{domain.HarnessClaudeCode: integrationChatDriver{
			harness: domain.HarnessClaudeCode, start: func() ports.ChatConversation { return agent },
		}},
		Log:   slog.New(slog.DiscardHandler),
		NewID: func() string { return fmt.Sprintf("crash-%d", nextID.Add(1)) },
	})
	t.Cleanup(func() { chat.StopAll(context.Background()) })
	manager := New(Deps{
		Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{path: t.TempDir()},
		Store: st, Messenger: &fakeMessenger{}, Chat: realQueueDrainLauncher{integrationChatLauncher{service: chat}},
		Lifecycle: records, DataDir: dataDir,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Logger:   slog.New(slog.DiscardHandler),
	})
	manager.browserCapabilities = browsersvc.NewAuthority()
	manager.runBackground = func(work func()) { work() }
	rec, _, _, err := manager.Spawn(ctx, ports.SpawnConfig{
		ProjectID: chatTestProject, Kind: domain.KindOrchestrator, RequestedMode: domain.SessionModeChat, Async: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(words string) error {
		return manager.DeliverDecisionAnswer(ctx, rec.ID, words, "dent-1", time.Now())
	}
	if err := deliver("the asking session is busy"); err != nil {
		t.Fatalf("first send = %v", err)
	}
	if err := deliver("the asking session ended"); !errors.Is(err, domain.ErrClientMessageConflict) {
		t.Fatalf("other words while the agent runs = %v, want a conflict", err)
	}

	if err := agent.Close(); err != nil { // the agent process dies
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, _, err := st.GetSession(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Activity.State == domain.ActivityExited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("activity after the crash = %q, want exited", current.Activity.State)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := deliver("the asking session ended"); !errors.Is(err, ErrAgentExited) {
		t.Fatalf("other words after the crash = %v, want ErrAgentExited", err)
	}
}

// The prompt and the guide state the limit in words, next to the hand-over
// message they describe. If the limit changes, those words must change with it.
func TestAgentsAreToldBothReasonsAnAnswerGoesToTheOrchestrator(t *testing.T) {
	guide, err := os.ReadFile("../skillassets/using-ao/commands/decision.md")
	if err != nil {
		t.Fatal(err)
	}
	minutes := fmt.Sprintf("%.0f minutes", BackgroundStartLimit.Minutes())
	for name, tt := range map[string]struct{ text, want string }{
		"prompt": {
			buildSystemPromptText(systemPromptConfig{Role: sessionPromptRoleOrchestrator}),
			"- If the session that raised a call has ended, or has been busy for " + minutes + ", its answer goes to the project's orchestrator and begins \"Decision on a call raised by\". Carry it out or hand it to a worker, then record the outcome. If the message says the session has been busy, it may still be running: check it before you start a replacement.\n",
		},
		"guide": {
			strings.Join(strings.Fields(string(guide)), " "),
			"- `\"Decision on a call raised by\"` sends the project orchestrator the answer for a session that has ended or has been busy for " + minutes + ". A busy session may still be running: check it before you start a replacement.",
		},
	} {
		if !strings.Contains(tt.text, tt.want) {
			t.Errorf("%s is missing %q", name, tt.want)
		}
	}
}
