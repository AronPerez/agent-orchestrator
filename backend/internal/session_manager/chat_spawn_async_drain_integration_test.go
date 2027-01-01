package sessionmanager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	browsersvc "github.com/aoagents/agent-orchestrator/backend/internal/service/browser"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type rejectingQueuedConversation struct{ *integrationChatConversation }

func (*rejectingQueuedConversation) SendTurn(context.Context, ports.ChatUserMessage) (ports.ChatTurnRef, error) {
	return ports.ChatTurnRef{}, errors.New("provider rejected queued turn")
}

type realQueueDrainLauncher struct{ integrationChatLauncher }

type failedClientRequestCommitStore struct{ *sqlite.Store }

func (*failedClientRequestCommitStore) CommitClientRequestSession(context.Context, domain.SessionID) error {
	return errors.New("first agent startup interrupted before request commit")
}

func (l realQueueDrainLauncher) DrainChatQueue(ctx context.Context, id domain.SessionID) error {
	return l.service.DrainQueued(ctx, id)
}

func TestIncompleteClientRequestAfterStartupCrashDoesNotReplayOpeningPrompt(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dataDir)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{
		ID: string(chatTestProject), Path: dataDir, Config: testRoleAgents(), RegisteredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	provider := newIntegrationChatConversation("provider-thread")
	var nextID atomic.Int64
	newChat := func() *chatsvc.Service {
		return chatsvc.New(chatsvc.Options{
			Store: st, Sessions: st,
			Drivers: integrationChatRegistry{domain.HarnessCodex: integrationChatDriver{
				harness: domain.HarnessCodex,
				start:   func() ports.ChatConversation { return provider },
			}},
			Log:   slog.New(slog.DiscardHandler),
			NewID: func() string { return fmt.Sprintf("startup-crash-%d", nextID.Add(1)) },
		})
	}
	firstChat := newChat()
	t.Cleanup(func() { firstChat.StopAll(context.Background()) })
	first := New(Deps{
		Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{path: t.TempDir()},
		Store: &failedClientRequestCommitStore{st}, Messenger: &fakeMessenger{},
		Chat:      realQueueDrainLauncher{integrationChatLauncher{service: firstChat}},
		Lifecycle: lifecycle.New(st, nil), DataDir: dataDir,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Logger:   slog.New(slog.DiscardHandler),
	})
	first.browserCapabilities = browsersvc.NewAuthority()
	first.runBackground = func(func()) {} // daemon dies before its scheduled startup runs
	cfg := asyncChatSpawnConfig("opening brief")
	cfg.ClientRequestID, cfg.ClientRequestHash = "draft-1", "v1:opening brief"
	if _, _, _, err := first.Spawn(ctx, cfg); !errors.Is(err, ErrSpawnCommit) {
		t.Fatalf("first create error = %v, want commit interruption", err)
	}
	rec, found, err := st.GetSessionByClientRequestID(ctx, cfg.ClientRequestID)
	if err != nil || !found || rec.ClientRequestCommitted {
		t.Fatalf("interrupted request = %+v, found=%v, err=%v", rec, found, err)
	}
	conversation, err := st.ConversationForSession(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := st.LoadConversationSnapshot(ctx, conversation.ID)
	if err != nil || len(queued.Turns) != 1 || queued.Turns[0].State != domain.TurnStateQueued || len(queued.Messages) != 1 {
		t.Fatalf("opening prompt before recovery: turns=%+v messages=%+v err=%v", queued.Turns, queued.Messages, err)
	}

	secondChat := newChat()
	t.Cleanup(func() { secondChat.StopAll(context.Background()) })
	second := New(Deps{
		Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{path: t.TempDir()},
		Store: st, Messenger: &fakeMessenger{},
		Chat:      realQueueDrainLauncher{integrationChatLauncher{service: secondChat}},
		Lifecycle: lifecycle.New(st, nil), DataDir: dataDir,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Logger:   slog.New(slog.DiscardHandler),
	})
	second.browserCapabilities = browsersvc.NewAuthority()
	second.runBackground = func(work func()) { work() }
	if _, _, _, err := second.Spawn(ctx, cfg); !errors.Is(err, ErrClientRequestIncomplete) {
		t.Fatalf("same-key retry error = %v, want incomplete request", err)
	}
	if err := second.FailInterruptedProvisioning(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ResumeAgentWithMode(ctx, rec.ID); err != nil {
		t.Fatalf("resume interrupted worker: %v", err)
	}
	if _, _, _, err := second.Spawn(ctx, cfg); !errors.Is(err, ErrClientRequestIncomplete) {
		t.Fatalf("same-key retry after recovery = %v, want incomplete request", err)
	}
	if err := secondChat.DrainQueued(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	final, err := st.LoadConversationSnapshot(ctx, conversation.ID)
	if err != nil || len(final.Turns) != 1 || len(final.Messages) != 1 {
		t.Fatalf("opening prompt after recovery: turns=%+v messages=%+v err=%v", final.Turns, final.Messages, err)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.sent) != 1 || provider.sent[0].Text != "opening brief" {
		t.Fatalf("provider prompts after retry and queue drain = %+v, want opening brief once", provider.sent)
	}
}

// The real Chat service used to swallow its queued dispatch error and tell
// Session Manager the initial drain succeeded, leaving a failed brief in a
// session marked ready with no Retry banner.
func TestAsyncChatSpawnRealDrainFailureStaysRetryable(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dataDir)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{
		ID: string(chatTestProject), Path: dataDir, Config: testRoleAgents(),
		RegisteredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	retryConversation := newIntegrationChatConversation("provider-thread")
	nextChatID := 0
	service := chatsvc.New(chatsvc.Options{
		Store: st, Sessions: st,
		Drivers: integrationChatRegistry{domain.HarnessCodex: integrationChatDriver{
			harness: domain.HarnessCodex,
			start: func() ports.ChatConversation {
				return &rejectingQueuedConversation{newIntegrationChatConversation("provider-thread")}
			},
			resume: func() ports.ChatConversation { return retryConversation },
		}},
		Log: slog.New(slog.DiscardHandler), NewID: func() string {
			nextChatID++
			return fmt.Sprintf("chat-drain-%d", nextChatID)
		},
	})
	t.Cleanup(func() { service.StopAll(context.Background()) })
	m := New(Deps{
		Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{path: t.TempDir()},
		Store: st, Messenger: &fakeMessenger{}, Chat: realQueueDrainLauncher{integrationChatLauncher{service: service}},
		Lifecycle: lifecycle.New(st, nil), DataDir: dataDir,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Logger:   slog.New(slog.DiscardHandler),
	})
	m.browserCapabilities = browsersvc.NewAuthority()
	deferred := deferredBackground(m)
	rec, _, _, err := m.Spawn(ctx, asyncChatSpawnConfig("opening brief"))
	if err != nil {
		t.Fatal(err)
	}
	(*deferred)[0]()
	conversation, err := st.ConversationForSession(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.LoadConversationSnapshot(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Turns) != 1 || snapshot.Turns[0].State != domain.TurnStateFailed {
		t.Fatalf("provider dispatch was not exercised: turns = %+v", snapshot.Turns)
	}
	if len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != "opening brief" {
		t.Fatalf("failed opening prompt is not visible for explicit retry: messages = %+v", snapshot.Messages)
	}
	stored, found, err := st.GetSession(ctx, rec.ID)
	if err != nil || !found {
		t.Fatalf("session: found=%v err=%v", found, err)
	}
	if stored.ProvisionState != domain.SessionProvisionFailed || !strings.Contains(stored.ProvisionError, "provider rejected queued turn") {
		t.Fatalf("failed opening turn left session state=%q error=%q; want retryable failure",
			stored.ProvisionState, stored.ProvisionError)
	}
	if _, err := m.ResumeAgentWithMode(ctx, rec.ID); err != nil {
		t.Fatalf("resume failed session before explicit turn retry: %v", err)
	}
	// SendTurn failed before returning a provider id, so automatic retry would
	// risk duplicate work if the provider actually accepted it. The visible
	// original remains available for an explicit user resend after recovery.
	if _, err := service.Send(ctx, rec.ID, ports.ChatUserMessage{
		Text: snapshot.Messages[0].Text, Origin: domain.MessageOriginHuman,
	}); err != nil {
		t.Fatalf("explicitly resend original brief: %v", err)
	}
	retryConversation.mu.Lock()
	defer retryConversation.mu.Unlock()
	if len(retryConversation.sent) != 1 || retryConversation.sent[0].Text != "opening brief" {
		t.Fatalf("explicit retry sent %+v, want original brief once", retryConversation.sent)
	}
}

const restartedTurnError = "controller ended before the turn completed"

// ownTurnIDs keeps two agents' provider turn ids apart, as real providers do.
// While ends is set, its agent goes on running after a stop until ends closes.
type ownTurnIDs struct {
	*integrationChatConversation
	ends     *chan struct{}
	stopHost func() error
}

// Terminate stops the chat host too, as the real adapters' Terminate does.
func (c ownTurnIDs) Terminate() error {
	return errors.Join(c.Close(), c.stopHost())
}

func (c ownTurnIDs) SendTurn(ctx context.Context, message ports.ChatUserMessage) (ports.ChatTurnRef, error) {
	ref, err := c.integrationChatConversation.SendTurn(ctx, message)
	ref.ProviderTurnID = c.providerID + "-" + ref.ProviderTurnID
	return ref, err
}

func (c ownTurnIDs) Close() error {
	if ends := *c.ends; ends != nil {
		go func() {
			<-ends
			_ = c.integrationChatConversation.Close()
		}()
		return nil
	}
	return c.integrationChatConversation.Close()
}

type failingStopLauncher struct{ realQueueDrainLauncher }

type refusingWorkerConversation struct{ ownTurnIDs }

func (refusingWorkerConversation) Terminate() error { return errors.New("stop refused") }

type observedWorkerStop struct {
	realQueueDrainLauncher
	done chan struct{}
	once sync.Once
}

func (l *observedWorkerStop) StopChat(ctx context.Context, id domain.SessionID) error {
	err := l.realQueueDrainLauncher.StopChat(ctx, id)
	l.once.Do(func() { close(l.done) })
	return err
}

func (failingStopLauncher) StopChat(context.Context, domain.SessionID) error {
	return errors.New("host unreachable")
}

type failingStartLauncher struct{ realQueueDrainLauncher }

func (failingStartLauncher) StartChat(context.Context, ChatStart) (ChatStarted, error) {
	return ChatStarted{}, errors.New("agent is not signed in")
}

// orchestratorRestartLab is a Chat orchestrator with a goal running and one queued behind it.
type orchestratorRestartLab struct {
	t            *testing.T
	store        *sqlite.Store
	chat         *chatsvc.Service
	manager      *Manager
	agents       []*integrationChatConversation
	first        domain.SessionRecord
	conversation string
	running      string
	queued       string
	agentEnds    chan struct{}
	hosts        string
	newChat      func() *chatsvc.Service
	worker       bool
}

func newOrchestratorRestartLab(t *testing.T) *orchestratorRestartLab {
	return newRestartLab(t, false)
}

func newRestartLab(t *testing.T, worker bool) *orchestratorRestartLab {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	lab := &orchestratorRestartLab{t: t, store: sqlitetest.MustOpenAt(t, dataDir), hosts: t.TempDir()}
	lab.worker = worker
	stopHost := func(ctx context.Context, id domain.SessionID) error {
		return persistenthost.Shutdown(ctx, lab.hosts, string(id))
	}
	if err := lab.store.UpsertProject(ctx, domain.ProjectRecord{
		ID: string(chatTestProject), Path: dataDir, Config: testRoleAgents(), RegisteredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	start := func() ports.ChatConversation {
		agent := newIntegrationChatConversation(fmt.Sprintf("thread-%d", len(lab.agents)+1))
		lab.agents = append(lab.agents, agent)
		conversation := ownTurnIDs{agent, &lab.agentEnds, func() error { return stopHost(context.Background(), lab.first.ID) }}
		if lab.worker {
			return refusingWorkerConversation{conversation}
		}
		return conversation
	}
	var nextID atomic.Int64
	lab.newChat = func() *chatsvc.Service {
		chat := chatsvc.New(chatsvc.Options{
			Store: lab.store, Sessions: lab.store, StopProviderHost: stopHost,
			Drivers: integrationChatRegistry{domain.HarnessClaudeCode: integrationChatDriver{harness: domain.HarnessClaudeCode, start: start, resume: start}},
			PageReader: chatsvc.SnapshotPageReaderFunc(func(ctx context.Context, conversationID string, before, after, limit int64) (chatsvc.ConversationRows, error) {
				rows, err := lab.store.LoadConversationSnapshotRange(ctx, conversationID, before, after, limit)
				return chatsvc.ConversationRows{
					Conversation: rows.Conversation, ActiveBranch: rows.ActiveBranch, Turns: rows.Turns, Messages: rows.Messages,
					Activities: rows.Activities, BatchedDeliveries: rows.BatchedDeliveries,
					OldestSequence: rows.OldestSequence, HasMoreBefore: rows.HasMoreBefore,
				}, err
			}),
			Log:   slog.New(slog.DiscardHandler),
			NewID: func() string { return fmt.Sprintf("restart-%d", nextID.Add(1)) },
		})
		t.Cleanup(func() { chat.StopAll(context.Background()) })
		return chat
	}
	lab.chat = lab.newChat()
	lab.manager = New(Deps{
		Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{path: t.TempDir()},
		Store: lab.store, Messenger: &fakeMessenger{}, Chat: realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}},
		Lifecycle: lifecycle.New(lab.store, nil), DataDir: dataDir,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Logger:   slog.New(slog.DiscardHandler),
	})
	lab.manager.browserCapabilities = browsersvc.NewAuthority()
	lab.manager.runBackground = func(work func()) { work() }
	lab.first = lab.spawn()
	conversation, err := lab.store.ConversationForSession(ctx, lab.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	lab.conversation = conversation.ID
	send := func(text string) string {
		turn, err := lab.chat.Send(ctx, lab.first.ID, ports.ChatUserMessage{Text: text, ClientMessageID: text, Origin: domain.MessageOriginAutomation})
		if err != nil {
			t.Fatal(err)
		}
		return turn.ID
	}
	lab.running, lab.queued = send("goal one"), send("goal two")
	lab.requireTurn("before the restart", lab.running, domain.TurnStateRunning, lab.first.ID, "")
	lab.requireTurn("before the restart", lab.queued, domain.TurnStateQueued, lab.first.ID, "")
	for _, activity := range []domain.ConversationActivity{
		{ID: "command", ProviderItemID: "command", Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning, Summary: "reading"},
		{ID: "approval", ProviderItemID: "approval", Kind: domain.ActivityKindApproval, Status: domain.ActivityStatusPending, Summary: "may I?"},
	} {
		if err := lab.store.UpsertActivity(ctx, lab.conversation, "thread-1-provider-turn-1", activity, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return lab
}

func (l *orchestratorRestartLab) spawn() domain.SessionRecord {
	l.t.Helper()
	kind := domain.KindOrchestrator
	if l.worker {
		kind = domain.KindWorker
	}
	rec, _, _, err := l.manager.Spawn(context.Background(), ports.SpawnConfig{
		ProjectID: chatTestProject, Kind: kind, RequestedMode: domain.SessionModeChat, Async: true,
	})
	if err != nil {
		l.t.Fatal(err)
	}
	return rec
}

func TestArchiveRetiredWorkerDoesNotSendQueuedTurnAfterForcedEnd(t *testing.T) {
	budget := retiredChatStopBudget
	retiredChatStopBudget = 300 * time.Millisecond
	t.Cleanup(func() { retiredChatStopBudget = budget })
	for _, state := range []domain.TurnState{domain.TurnStateInterrupted, domain.TurnStateCompleted} {
		t.Run(string(state), func(t *testing.T) {
			lab := newRestartLab(t, true)
			launcher := &observedWorkerStop{realQueueDrainLauncher: realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}}, done: make(chan struct{})}
			lab.manager.chat = launcher
			forced := false
			lab.manager.forceEndChat = func(ctx context.Context, _, _ string) error {
				select {
				case <-launcher.done:
				case <-time.After(3 * time.Second):
					return errors.New("stop did not return")
				}
				forced = true
				lab.agents[0].events <- ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "thread-1-provider-turn-1", TurnState: state}
				lab.agents[0].events <- ports.ChatEvent{Kind: ports.ChatEventControllerState, ControllerState: ports.ChatControllerReady}
				lab.agents[0].events <- ports.ChatEvent{Kind: ports.ChatEventControllerState, ControllerState: ports.ChatControllerReady}
				return lab.agents[0].Close()
			}
			if _, err := lab.manager.Kill(context.Background(), lab.first.ID); err != nil {
				t.Fatalf("archive worker: %v", err)
			}
			if !forced {
				t.Fatal("worker was not forcibly ended")
			}
			lab.agents[0].mu.Lock()
			defer lab.agents[0].mu.Unlock()
			if len(lab.agents[0].sent) != 1 {
				t.Fatalf("provider received %d turns, want only the original", len(lab.agents[0].sent))
			}
		})
	}
}

func (l *orchestratorRestartLab) requireTurn(step, id string, state domain.TurnState, handler domain.SessionID, message string) {
	l.t.Helper()
	turn, err := l.store.TurnByID(context.Background(), id)
	if err != nil {
		l.t.Fatal(err)
	}
	if turn.State != state || turn.HandledBySessionID != handler || turn.ErrorMessage != message {
		l.t.Errorf("%s: turn %s = %s of %s (%q), want %s of %s (%q)", step, id, turn.State, turn.HandledBySessionID, turn.ErrorMessage, state, handler, message)
	}
}

func (l *orchestratorRestartLab) requireActivitiesClosed(step string) {
	l.t.Helper()
	snapshot, err := l.store.LoadConversationSnapshot(context.Background(), l.conversation)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, activity := range snapshot.Activities {
		if activity.TurnID == l.running && activity.Status != domain.ActivityStatusFailed {
			l.t.Errorf("%s: %s of the cut-off turn is still %s", step, activity.Summary, activity.Status)
		}
	}
}

func TestRestartOrchestratorMidTurnClosesItAndHandsOverTheQueue(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)

	old, _, err := lab.store.GetSession(ctx, lab.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
		t.Fatal(err)
	}
	lab.requireTurn("retired", lab.running, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
	lab.requireActivitiesClosed("retired")
	lab.requireAgentStopped()
	late, err := lab.store.ProjectProviderEvent(ctx, lab.conversation, lab.first.ID, old.Metadata.ControllerGeneration,
		"late", "turn/completed", "{}", time.Now(), func(context.Context) error { return nil })
	if err != nil || late {
		t.Errorf("late event of the replaced agent: written=%v err=%v, want dropped", late, err)
	}
	// The conversation is still the retired orchestrator's, so nothing moves yet.
	if err := lab.manager.ReconcileStartupSafety(ctx); err != nil {
		t.Fatal(err)
	}
	lab.requireTurn("retired", lab.queued, domain.TurnStateQueued, lab.first.ID, "")

	second := lab.spawn()
	if err := lab.chat.DrainQueued(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	lab.requireTurn("replaced", lab.queued, domain.TurnStateRunning, second.ID, "")
	if len(lab.agents) != 2 || len(lab.agents[1].sent) != 1 || lab.agents[1].sent[0].Text != "goal two" {
		t.Fatalf("new agent was sent %+v, want the queued goal once", lab.agents[len(lab.agents)-1].sent)
	}
	running, err := lab.store.ListVisibleRunningTurnProviderIDs(ctx, lab.conversation)
	if err != nil || len(running) != 1 {
		t.Errorf("running turns = %v (%v), want only the new orchestrator's, so its commands have an origin", running, err)
	}
	listed, err := lab.chat.SnapshotPage(ctx, second.ID, 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(listed.Turns, func(turn domain.ConversationTurn) bool { return turn.ID == lab.queued }) {
		t.Error("the goal the new orchestrator works on is not listed under it")
	}

	if _, err := lab.manager.Kill(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	lab.requireTurn("new orchestrator stopped", lab.queued, domain.TurnStateFailed, second.ID, "controller ended before the turn completed")
}

// An orchestrator restarted by an earlier version left its turns behind; the next start closes them.
func TestStartupClosesTurnsAReplacedOrchestratorLeft(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	second, err := lab.store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: chatTestProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionReady, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The conversation moves on while the first is still up, so nothing is handed over.
	if _, err := lab.store.CreateConversation(ctx, "unused", domain.ConversationScopeProject, chatTestProject, second.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.New(lab.store, nil).MarkTerminated(ctx, lab.first.ID); err != nil {
		t.Fatal(err)
	}
	lab.requireTurn("left behind", lab.running, domain.TurnStateRunning, lab.first.ID, "")

	for _, step := range []string{"first startup", "second startup"} {
		if err := lab.manager.ReconcileStartupSafety(ctx); err != nil {
			t.Fatal(err)
		}
		lab.requireTurn(step, lab.running, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
		lab.requireTurn(step, lab.queued, domain.TurnStateQueued, second.ID, "")
		lab.requireActivitiesClosed(step)
	}
}

func TestRestartOrchestratorNeverResendsAStartedGoal(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	third, err := lab.chat.Send(ctx, lab.first.ID, ports.ChatUserMessage{Text: "goal three", ClientMessageID: "goal three", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	// Goal two is on its way into the running turn, then the account hits its usage limit.
	if _, err := lab.store.ReserveQueuedTurnForPromotion(ctx, lab.conversation, lab.queued, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := lab.store.SettleTurn(ctx, lab.conversation, "thread-1-provider-turn-1", domain.TurnStateFailed,
		"You've hit your usage limit. Please try again later.", time.Now()); err != nil {
		t.Fatal(err)
	}
	requireHeld := func(step string) {
		t.Helper()
		if held, err := lab.store.ConversationQueueHeld(ctx, lab.conversation, time.Now()); err != nil || !held {
			t.Errorf("%s: queue held = %v (%v), want held", step, held, err)
		}
	}
	requireHeld("before the restart")

	if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
		t.Fatal(err)
	}
	requireHeld("retired")
	// A new orchestrator releases the hold, as it always has.
	second := lab.spawn()
	if err := lab.chat.DrainQueued(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	lab.requireTurn("replaced", lab.queued, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
	lab.requireTurn("replaced", third.ID, domain.TurnStateRunning, second.ID, "")
	if sent := lab.agents[len(lab.agents)-1].sent; len(sent) != 1 || sent[0].Text != "goal three" {
		t.Errorf("new agent was sent %+v, want only the goal nobody had started", sent)
	}
}

func TestRestartOrchestratorStopsAnIdleAgent(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	rec, _, err := lab.store.GetSession(ctx, lab.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Activity.State = domain.ActivityIdle
	if err := lab.store.UpdateSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := lab.manager.RetireIdleForReplacement(ctx, lab.first.ID); err != nil {
		t.Fatal(err)
	}
	lab.requireAgentStopped()
}

// requireRefused restarts and expects nothing to have happened to the worktree:
// an agent not confirmed stopped may still be writing there.
func (l *orchestratorRestartLab) requireRefused() {
	l.t.Helper()
	ctx := context.Background()
	started := time.Now()
	if err := l.manager.RetireForReplacement(ctx, l.first.ID); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
		l.t.Fatalf("retire = %v, want a refusal while the agent is not confirmed stopped", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		l.t.Errorf("retire took %s, want it bounded by the stop budget", took)
	}
	l.requireLeftAlone()
}

func (l *orchestratorRestartLab) requireArchiveRefused() {
	l.t.Helper()
	started := time.Now()
	if _, err := l.manager.RequestKill(context.Background(), l.first.ID); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
		l.t.Errorf("archive = %v, want a refusal while the agent is not confirmed stopped", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		l.t.Errorf("archive took %s, want it bounded by the stop budget", took)
	}
	l.requireLeftAlone()
}

func (l *orchestratorRestartLab) requireLeftAlone() {
	l.t.Helper()
	ctx := context.Background()
	rec, _, err := l.store.GetSession(ctx, l.first.ID)
	if err != nil || rec.IsTerminated || rec.Activity.State != domain.ActivityExited {
		l.t.Errorf("old orchestrator = terminated %v, %s (%v), want live and exited", rec.IsTerminated, rec.Activity.State, err)
	}
	if ws := l.manager.workspace.(*fakeWorkspace); len(ws.calls) != 0 || ws.destroyed != 0 {
		l.t.Errorf("worktree was touched: %v, removed %d times", ws.calls, ws.destroyed)
	}
	l.requireTurn("refused", l.running, domain.TurnStateFailed, l.first.ID, restartedTurnError)
	l.requireTurn("refused", l.queued, domain.TurnStateQueued, l.first.ID, "")
}

func TestRestartOrchestratorWaitsForItsAgentToStop(t *testing.T) {
	budget := retiredChatStopBudget
	retiredChatStopBudget = 200 * time.Millisecond
	t.Cleanup(func() { retiredChatStopBudget = budget })

	t.Run("the agent goes on running", func(t *testing.T) {
		ctx := context.Background()
		lab := newOrchestratorRestartLab(t)
		lab.agentEnds = make(chan struct{})
		end := sync.OnceFunc(func() { close(lab.agentEnds) })
		t.Cleanup(end)
		lab.requireRefused()

		end()
		if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
			t.Fatalf("second restart, after the agent ended: %v", err)
		}
		lab.agentEnds = nil
		second := lab.spawn()
		if err := lab.chat.DrainQueued(ctx, second.ID); err != nil {
			t.Fatal(err)
		}
		lab.requireTurn("replaced", lab.queued, domain.TurnStateRunning, second.ID, "")
	})

	t.Run("the stop fails", func(t *testing.T) {
		lab := newOrchestratorRestartLab(t)
		lab.manager.chat = failingStopLauncher{realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}}}
		lab.requireRefused()
	})
}

func TestRetireForReplacement_WorkspaceProjectKeepsReposWhileTheChatAgentHasNotStopped(t *testing.T) {
	m, st, _, ws := newLifecycleManager()
	m.chat = failingStopLauncher{}
	rec := seedNativeWorkspaceProject(st, "mer-orch", domain.KindOrchestrator)
	rec.Mode = domain.SessionModeChat
	st.sessions[rec.ID] = rec

	if err := m.RetireForReplacement(context.Background(), rec.ID); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
		t.Fatalf("retire = %v, want a refusal", err)
	}
	if st.sessions[rec.ID].IsTerminated || len(st.worktrees[rec.ID]) != 2 || len(ws.calls) != 0 {
		t.Errorf("terminated = %v, repo rows = %d, workspace calls = %v; want the session and both repos untouched",
			st.sessions[rec.ID].IsTerminated, len(st.worktrees[rec.ID]), ws.calls)
	}
}

func TestArchiveOrchestratorWaitsForItsAgentToStop(t *testing.T) {
	budget := retiredChatStopBudget
	retiredChatStopBudget = 200 * time.Millisecond
	t.Cleanup(func() { retiredChatStopBudget = budget })

	// A refused archive leaves the queued goal to whatever ends the old orchestrator: an archive drops it, a restart hands it over.
	for name, tc := range map[string]struct{ restartRefusedFirst, thenRestart bool }{
		"refused archive, then archive":                  {},
		"refused restart, refused archive, then archive": {restartRefusedFirst: true},
		"refused archive, then restart":                  {thenRestart: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			lab := newOrchestratorRestartLab(t)
			lab.manager.killTeardown = 3 * time.Second
			lab.agentEnds = make(chan struct{})
			end := sync.OnceFunc(func() { close(lab.agentEnds) })
			t.Cleanup(end)
			if tc.restartRefusedFirst {
				lab.requireRefused()
			}
			lab.requireArchiveRefused()
			if tc.restartRefusedFirst {
				lab.requireRefused()
			}

			end()
			// Returns once the old agent's event stream has ended and been cleaned up.
			if err := lab.chat.StopChat(ctx, lab.first.ID); err != nil {
				t.Fatal(err)
			}
			var sent []string
			if tc.thenRestart {
				if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
					t.Fatalf("restart, after the agent ended: %v", err)
				}
				sent = []string{"goal two"}
			} else if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
				t.Fatalf("second archive, after the agent ended: %v", err)
			} else {
				lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, domain.TurnErrorNeverDelivered)
			}
			rec, _, err := lab.store.GetSession(ctx, lab.first.ID)
			if err != nil || !rec.IsTerminated {
				t.Fatalf("old orchestrator = terminated %v (%v), want ended", rec.IsTerminated, err)
			}
			lab.agentEnds = nil
			second := lab.spawn()
			if err := lab.chat.DrainQueued(ctx, second.ID); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, message := range lab.agents[len(lab.agents)-1].sent {
				got = append(got, message.Text)
			}
			if len(lab.agents) != 2 || !slices.Equal(got, sent) {
				t.Fatalf("%d agents, new one was sent %q, want %q", len(lab.agents), got, sent)
			}
		})
	}

	for name, folder := range map[string]error{"clean folder": nil, "uncommitted files": ports.ErrWorkspaceDirty} {
		t.Run("the stop fails, "+name, func(t *testing.T) {
			lab := newOrchestratorRestartLab(t)
			lab.manager.workspace.(*fakeWorkspace).destroyErr = folder
			lab.manager.chat = failingStopLauncher{realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}}}
			lab.requireArchiveRefused()
		})
	}

	t.Run("an orchestrator that never started keeps its goals for the next one", func(t *testing.T) {
		ctx := context.Background()
		lab := newOrchestratorRestartLab(t)
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
			t.Fatal(err)
		}
		lab.manager.chat = failingStartLauncher{realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}}}
		start := deferredBackground(lab.manager)
		second := lab.spawn()
		waiting, err := lab.chat.QueueUserMessage(ctx, second.ID, ports.ChatUserMessage{Text: "goal three", Origin: domain.MessageOriginHuman})
		if err != nil {
			t.Fatal(err)
		}
		(*start)[0]()
		if _, err := lab.manager.RequestKill(ctx, second.ID); err != nil {
			t.Fatal(err)
		}
		lab.requireTurn("archived", waiting.ID, domain.TurnStateQueued, second.ID, "")
	})

	t.Run("an agent that stops is archived as before, with its queued goals", func(t *testing.T) {
		lab := newOrchestratorRestartLab(t)
		if _, err := lab.manager.RequestKill(context.Background(), lab.first.ID); err != nil {
			t.Fatal(err)
		}
		lab.requireAgentStopped()
		lab.requireTurn("archived", lab.running, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
		lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, domain.TurnErrorNeverDelivered)
	})

	t.Run("its chat host is already gone", func(t *testing.T) {
		lab := newOrchestratorRestartLab(t)
		hosts := t.TempDir()
		afterRestart := chatsvc.New(chatsvc.Options{
			Store: lab.store, Sessions: lab.store, Log: slog.New(slog.DiscardHandler),
			StopProviderHost: func(ctx context.Context, id domain.SessionID) error {
				return persistenthost.Shutdown(ctx, hosts, string(id))
			},
		})
		lab.manager.chat = realQueueDrainLauncher{integrationChatLauncher{service: afterRestart}}
		if _, err := lab.manager.RequestKill(context.Background(), lab.first.ID); err != nil {
			t.Fatal(err)
		}
		if rec, _, err := lab.store.GetSession(context.Background(), lab.first.ID); err != nil || !rec.IsTerminated {
			t.Fatalf("orchestrator = terminated %v (%v), want archived", rec.IsTerminated, err)
		}
	})
}

func TestArchiveOrchestrator_WorkspaceProjectKeepsReposAndSubagentsWhileTheChatAgentHasNotStopped(t *testing.T) {
	m, st, _, ws := newLifecycleManager()
	m.chat = failingStopLauncher{}
	rec := seedNativeWorkspaceProject(st, "mer-orch", domain.KindOrchestrator)
	rec.Mode = domain.SessionModeChat
	st.sessions[rec.ID] = rec
	st.sessions["mer-sub"] = domain.SessionRecord{
		ID: "mer-sub", ProjectID: "mer", Kind: domain.KindSubagent, ParentSessionID: rec.ID, Mode: domain.SessionModeChat,
	}

	if _, err := m.RequestKill(context.Background(), rec.ID); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
		t.Fatalf("archive = %v, want a refusal", err)
	}
	if st.sessions[rec.ID].IsTerminated || st.sessions["mer-sub"].IsTerminated || len(st.worktrees[rec.ID]) != 2 || len(ws.calls) != 0 {
		t.Errorf("terminated = %v, subagent ended = %v, repo rows = %d, workspace calls = %v; want all untouched",
			st.sessions[rec.ID].IsTerminated, st.sessions["mer-sub"].IsTerminated, len(st.worktrees[rec.ID]), ws.calls)
	}
}

func TestArchiveStaysPossibleWithoutAnUnconfirmedOrchestratorStop(t *testing.T) {
	for name, tc := range map[string]struct {
		kind domain.SessionKind
		chat ChatLauncher
	}{
		"orchestrator without a chat service": {kind: domain.KindOrchestrator},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _, _ := newLifecycleManager()
			m.chat = tc.chat
			st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: tc.kind, Mode: domain.SessionModeChat}
			if _, err := m.RequestKill(context.Background(), "mer-1"); err != nil {
				t.Fatal(err)
			}
			if !st.sessions["mer-1"].IsTerminated {
				t.Error("session was not archived")
			}
		})
	}
}

func TestRestartOrchestratorThatFailsLaterLeavesTheOldOneExited(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	lab.manager.workspace.(*fakeWorkspace).stashErr = errors.New("disk full")

	if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err == nil {
		t.Fatal("retire succeeded, want the stash failure")
	}
	rec, _, err := lab.store.GetSession(ctx, lab.first.ID)
	if err != nil || rec.IsTerminated || rec.Activity.State != domain.ActivityExited {
		t.Errorf("old orchestrator = terminated %v, %s (%v), want live and exited", rec.IsTerminated, rec.Activity.State, err)
	}
	lab.requireTurn("failed retire", lab.running, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
	lab.requireTurn("failed retire", lab.queued, domain.TurnStateQueued, lab.first.ID, "")
}

func (l *orchestratorRestartLab) requireAgentStopped() {
	l.t.Helper()
	select {
	case <-l.agents[0].events:
	default:
		l.t.Error("the replaced orchestrator's agent was left running")
	}
}

// hungAgentLauncher ends the agent's event stream and then fails, as a stop does
// when the agent's process goes on running.
type hungAgentLauncher struct{ realQueueDrainLauncher }

func (l hungAgentLauncher) StopChat(ctx context.Context, id domain.SessionID) error {
	return errors.Join(l.realQueueDrainLauncher.StopChat(ctx, id), errors.New("agent process did not exit"))
}

// leavingPersonLauncher cancels the archive request while the agent stops.
type leavingPersonLauncher struct {
	realQueueDrainLauncher
	leave context.CancelFunc
}

func (l leavingPersonLauncher) StopChat(ctx context.Context, id domain.SessionID) error {
	l.leave()
	return l.realQueueDrainLauncher.StopChat(ctx, id)
}

type brokenArchiveStore struct {
	*sqlite.Store
	retireFails, dropFails bool
}

func (s *brokenArchiveStore) CloseRetiredController(ctx context.Context, id domain.SessionID, now time.Time) error {
	if s.retireFails {
		return errors.New("disk full")
	}
	return s.Store.CloseRetiredController(ctx, id, now)
}

func (s *brokenArchiveStore) CleanupOwnedControllerWork(ctx context.Context, id domain.SessionID, conversationID, generation string, keepHeldQueue bool, now time.Time) (bool, error) {
	if s.dropFails {
		return false, errors.New("disk full")
	}
	return s.Store.CleanupOwnedControllerWork(ctx, id, conversationID, generation, keepHeldQueue, now)
}

func (l *orchestratorRestartLab) launcher() realQueueDrainLauncher {
	return realQueueDrainLauncher{integrationChatLauncher{service: l.chat}}
}

// sendPersonMessage queues a person's message behind the orchestrator's goals.
func (l *orchestratorRestartLab) sendPersonMessage() string {
	l.t.Helper()
	turn, err := l.chat.Send(context.Background(), l.first.ID, ports.ChatUserMessage{
		Text: "a person's message", ClientMessageID: "person", Origin: domain.MessageOriginHuman,
	})
	if err != nil {
		l.t.Fatal(err)
	}
	l.requireTurn("waiting", turn.ID, domain.TurnStateQueued, l.first.ID, "")
	return turn.ID
}

func (l *orchestratorRestartLab) requireDropped(step string, person string) {
	l.t.Helper()
	rec, _, err := l.store.GetSession(context.Background(), l.first.ID)
	if err != nil || !rec.IsTerminated {
		l.t.Fatalf("%s: old orchestrator = terminated %v (%v), want ended", step, rec.IsTerminated, err)
	}
	for _, id := range []string{l.queued, person} {
		l.requireTurn(step, id, domain.TurnStateFailed, l.first.ID, domain.TurnErrorNeverDelivered)
	}
}

// handedOver starts the next orchestrator and returns what it was sent.
func (l *orchestratorRestartLab) handedOver() []string {
	l.t.Helper()
	return l.sentTo(l.spawn())
}

// sentTo finishes every turn the next orchestrator is given and returns what it was sent.
func (l *orchestratorRestartLab) sentTo(second domain.SessionRecord) []string {
	l.t.Helper()
	ctx := context.Background()
	if err := l.chat.DrainQueued(ctx, second.ID); err != nil {
		l.t.Fatal(err)
	}
	agent := l.agents[len(l.agents)-1]
	sent := func() []string {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		texts := make([]string, 0, len(agent.sent))
		for _, message := range agent.sent {
			texts = append(texts, message.Text)
		}
		return texts
	}
	for finished := 0; finished < len(sent()); finished++ {
		running, err := l.store.ListVisibleRunningTurnProviderIDs(ctx, l.conversation)
		if err != nil || len(running) != 1 {
			l.t.Fatalf("running turns = %v (%v), want one", running, err)
		}
		agent.events <- ports.ChatEvent{
			Kind: ports.ChatEventTurnCompleted, ProviderConversationID: agent.providerID,
			ProviderTurnID: running[0], TurnState: domain.TurnStateCompleted,
		}
		// The next event is read only once this one, and the dispatch it starts, are done.
		agent.events <- ports.ChatEvent{Kind: ports.ChatEventControllerState, ControllerState: ports.ChatControllerReady}
		if err := l.chat.DrainQueued(ctx, second.ID); err != nil {
			l.t.Fatal(err)
		}
	}
	if len(l.agents) != 2 {
		l.t.Fatalf("%d agents, want the old one and the new one", len(l.agents))
	}
	return sent()
}

// An archive that is refused after the agent's event stream has ended must keep
// what waits behind the turn, for the next orchestrator or the next archive.
func TestRefusedArchiveKeepsTheWaitingMessages(t *testing.T) {
	ends := map[string]func(*Manager, context.Context, domain.SessionID) error{
		"archive": func(m *Manager, ctx context.Context, id domain.SessionID) error {
			_, err := m.RequestKill(ctx, id)
			return err
		},
		"project removal": func(m *Manager, ctx context.Context, id domain.SessionID) error {
			_, err := m.Kill(ctx, id)
			return err
		},
	}
	refused := func(t *testing.T, end string) (*orchestratorRestartLab, string) {
		t.Helper()
		lab := newOrchestratorRestartLab(t)
		person := lab.sendPersonMessage()
		lab.manager.chat = hungAgentLauncher{lab.launcher()}
		if err := ends[end](lab.manager, context.Background(), lab.first.ID); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
			t.Fatalf("%s = %v, want a refusal", end, err)
		}
		lab.requireAgentStopped()
		lab.requireLeftAlone()
		lab.requireActivitiesClosed("refused")
		lab.requireTurn("refused", person, domain.TurnStateQueued, lab.first.ID, "")
		lab.manager.chat = lab.launcher()
		return lab, person
	}

	for end := range ends {
		t.Run(end+", then restart", func(t *testing.T) {
			lab, _ := refused(t, end)
			if err := lab.manager.RetireForReplacement(context.Background(), lab.first.ID); err != nil {
				t.Fatalf("restart: %v", err)
			}
			if got, want := lab.handedOver(), []string{"goal two", "a person's message"}; !slices.Equal(got, want) {
				t.Errorf("new orchestrator was sent %q, want %q", got, want)
			}
		})
		t.Run(end+", then again", func(t *testing.T) {
			lab, person := refused(t, end)
			if err := ends[end](lab.manager, context.Background(), lab.first.ID); err != nil {
				t.Fatalf("second %s: %v", end, err)
			}
			lab.requireDropped("ended", person)
			if got := lab.handedOver(); len(got) != 0 {
				t.Errorf("new orchestrator was sent %q, want nothing", got)
			}
		})
	}
}

func TestArchiveDropsTheWaitingMessages(t *testing.T) {
	for name, arrange := range map[string]func(*orchestratorRestartLab, context.CancelFunc){
		"the agent stops": func(*orchestratorRestartLab, context.CancelFunc) {},
		"the person leaves while the agent stops": func(lab *orchestratorRestartLab, leave context.CancelFunc) {
			lab.manager.chat = leavingPersonLauncher{lab.launcher(), leave}
		},
		"a usage limit holds them": func(lab *orchestratorRestartLab, _ context.CancelFunc) {
			ctx := context.Background()
			if err := lab.store.SettleTurn(ctx, lab.conversation, "thread-1-provider-turn-1", domain.TurnStateFailed,
				"You've hit your usage limit. Please try again later.", time.Now()); err != nil {
				lab.t.Fatal(err)
			}
			if held, err := lab.store.ConversationQueueHeld(ctx, lab.conversation, time.Now()); err != nil || !held {
				lab.t.Fatalf("queue held = %v (%v), want held", held, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newOrchestratorRestartLab(t)
			person := lab.sendPersonMessage()
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			arrange(lab, leave)
			if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
				t.Fatal(err)
			}
			lab.requireDropped("archived", person)
			lab.manager.chat = lab.launcher()
			if got := lab.handedOver(); len(got) != 0 {
				t.Errorf("new orchestrator was sent %q, want nothing", got)
			}
		})
	}
}

// After a service restart that did not attach the chat, no controller holds the
// queue. An archive still drops it, and a restart still hands it over.
func TestWaitingMessagesOfAnUnattachedChat(t *testing.T) {
	ctx := context.Background()
	unattached := func(t *testing.T) (*orchestratorRestartLab, string) {
		t.Helper()
		lab := newOrchestratorRestartLab(t)
		person := lab.sendPersonMessage()
		lab.chat = lab.newChat()
		lab.manager.chat = lab.launcher()
		if lab.chat.HasLiveChatController(lab.first.ID) {
			t.Fatal("the chat is still attached")
		}
		return lab, person
	}
	requireHandedOver := func(lab *orchestratorRestartLab) {
		lab.t.Helper()
		if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
			lab.t.Fatalf("restart: %v", err)
		}
		if got, want := lab.handedOver(), []string{"goal two", "a person's message"}; !slices.Equal(got, want) {
			lab.t.Errorf("new orchestrator was sent %q, want %q", got, want)
		}
	}

	t.Run("an archive drops them", func(t *testing.T) {
		lab, person := unattached(t)
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
			t.Fatal(err)
		}
		lab.requireDropped("archived", person)
		if got := lab.handedOver(); len(got) != 0 {
			t.Errorf("new orchestrator was sent %q, want nothing", got)
		}
	})
	t.Run("a restart hands them over", func(t *testing.T) {
		lab, _ := unattached(t)
		requireHandedOver(lab)
	})
	t.Run("a refused archive keeps them", func(t *testing.T) {
		lab, person := unattached(t)
		lab.manager.chat = hungAgentLauncher{lab.launcher()}
		lab.requireArchiveRefused()
		lab.requireTurn("refused", person, domain.TurnStateQueued, lab.first.ID, "")
		lab.manager.chat = lab.launcher()
		requireHandedOver(lab)
	})
}

// Only the archive that ends an orchestrator drops what waits behind it. An
// ended one's queue is the next orchestrator's.
func TestArchivingAnEndedOrchestratorKeepsTheWaitingMessages(t *testing.T) {
	ctx := context.Background()
	restarted := func(t *testing.T) (*orchestratorRestartLab, string) {
		t.Helper()
		lab := newOrchestratorRestartLab(t)
		person := lab.sendPersonMessage()
		if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
			t.Fatalf("restart: %v", err)
		}
		return lab, person
	}
	archiveOld := func(lab *orchestratorRestartLab, person string) {
		lab.t.Helper()
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
			lab.t.Fatal(err)
		}
		for _, id := range []string{lab.queued, person} {
			lab.requireTurn("ended one archived", id, domain.TurnStateQueued, lab.first.ID, "")
		}
	}
	requireDelivered := func(lab *orchestratorRestartLab, got []string) {
		lab.t.Helper()
		if want := []string{"goal two", "a person's message"}; !slices.Equal(got, want) {
			lab.t.Errorf("new orchestrator was sent %q, want %q", got, want)
		}
	}

	t.Run("before the new one has taken over", func(t *testing.T) {
		lab, person := restarted(t)
		start := deferredBackground(lab.manager)
		second := lab.spawn()
		archiveOld(lab, person)
		(*start)[0]()
		requireDelivered(lab, lab.sentTo(second))
	})
	t.Run("with no new one yet", func(t *testing.T) {
		lab, person := restarted(t)
		archiveOld(lab, person)
		archiveOld(lab, person)
		requireDelivered(lab, lab.handedOver())
	})
}

func (l integrationChatLauncher) StopChatKeepingWaiting(ctx context.Context, id domain.SessionID) (func(context.Context) error, error) {
	return l.service.StopChatKeepingWaiting(ctx, id)
}

func (l integrationChatLauncher) FlushChatOutput(ctx context.Context, id domain.SessionID) {
	l.service.FlushOutput(ctx, id)
}

// failingStopLauncher is also used with no chat service behind it.
func (failingStopLauncher) FlushChatOutput(context.Context, domain.SessionID) {}

// Output the agent streamed before an archive began stays in the archived chat,
// also the part that was still waiting to be written.
func TestArchiveKeepsTheOutputReceivedBeforeIt(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	agent := lab.agents[0]
	const opening, tail = "the invented seed list is sorted by name, ", "then by harvest month"
	stream := func(delta string) {
		agent.events <- ports.ChatEvent{
			Kind: ports.ChatEventMessageDelta, ProviderConversationID: agent.providerID,
			ProviderTurnID: "thread-1-provider-turn-1", ProviderItemID: "reply", Delta: delta,
		}
	}
	holds := func(text string) bool {
		snapshot, err := lab.store.LoadConversationSnapshot(ctx, lab.conversation)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(snapshot.Messages, func(message domain.ConversationMessage) bool { return message.Text == text })
	}
	// The opening is written at once; what follows it closely waits to be batched.
	stream(opening)
	for deadline := time.Now().Add(5 * time.Second); !holds(opening); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the opening of the reply was not written")
		}
	}
	stream(tail)
	if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
		t.Fatal(err)
	}
	if !holds(opening + tail) {
		t.Error("the archived chat lost the end of the reply received before the archive")
	}
}

func TestArchiveThatCannotWriteIsFinishedByTheNext(t *testing.T) {
	ctx := context.Background()

	t.Run("retiring fails, so nothing is stopped", func(t *testing.T) {
		lab := newOrchestratorRestartLab(t)
		person := lab.sendPersonMessage()
		broken := &brokenArchiveStore{Store: lab.store, retireFails: true}
		lab.manager.store = broken
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err == nil {
			t.Fatal("archive succeeded, want the write failure")
		}
		select {
		case <-lab.agents[0].events:
			t.Fatal("the agent was stopped")
		default:
		}
		lab.requireTurn("refused", lab.running, domain.TurnStateRunning, lab.first.ID, "")
		lab.requireTurn("refused", person, domain.TurnStateQueued, lab.first.ID, "")

		broken.retireFails = false
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
			t.Fatalf("second archive: %v", err)
		}
		lab.requireDropped("archived", person)
	})

	t.Run("dropping fails after the agent stopped", func(t *testing.T) {
		lab := newOrchestratorRestartLab(t)
		person := lab.sendPersonMessage()
		broken := &brokenArchiveStore{Store: lab.store, dropFails: true}
		lab.manager.store = broken
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err == nil {
			t.Fatal("archive succeeded, want the write failure")
		}
		lab.requireTurn("failed drop", person, domain.TurnStateQueued, lab.first.ID, "")

		broken.dropFails = false
		if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
			t.Fatalf("second archive: %v", err)
		}
		lab.requireDropped("archived", person)
	})
}
