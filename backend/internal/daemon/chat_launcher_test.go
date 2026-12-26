package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestChatLauncherForwardsSessionRelay(t *testing.T) {
	// Exercise the production wrapper through the required launcher interface,
	// rather than a fake that accidentally supplies extra methods.
	store := sqlitetest.MustOpen(t)
	created, err := store.CreateSession(context.Background(), domain.SessionRecord{
		Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
	})
	if err != nil {
		t.Fatal(err)
	}
	var launcher sessionmanager.ChatLauncher = chatLauncher{svc: chatsvc.New(chatsvc.Options{Sessions: store})}
	for _, tc := range []struct {
		name, clientID string
		options        ports.MessageDeliveryOptions
	}{
		{name: "session-origin send", options: ports.MessageDeliveryOptions{SenderSessionID: "orchestrator-1"}},
		{name: "user-authored outbox replay", clientID: "queued-message-1", options: ports.MessageDeliveryOptions{AuthoredByUser: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := launcher.RelaySessionChatTurn(context.Background(), created.ID, "direction", tc.clientID, tc.options)
			// No controller was started: reaching this service error proves forwarding
			// across the real wrapper instead of failing with session relay unavailable.
			if id != "" || !errors.Is(err, chatsvc.ErrNoController) {
				t.Fatalf("relay = (%q, %v), want chat service's missing-controller error", id, err)
			}
		})
	}
}

type chatRelayFault func(context.Context, *testing.T, *sqlite.Store, chatLauncher, domain.SessionID, string, string) error

func replyLostAfterAccept(ctx context.Context, t *testing.T, _ *sqlite.Store, chat chatLauncher, id domain.SessionID, text, clientID string) error {
	if _, err := chat.RelaySessionChatTurn(ctx, id, text, clientID, ports.MessageDeliveryOptions{}); err != nil {
		t.Errorf("relay: %v", err)
	}
	return context.DeadlineExceeded
}

func neverReachedTheChat(context.Context, *testing.T, *sqlite.Store, chatLauncher, domain.SessionID, string, string) error {
	return chatsvc.ErrNoController
}

func noAnswerFromTheProvider(ctx context.Context, t *testing.T, store *sqlite.Store, chat chatLauncher, id domain.SessionID, text, clientID string) error {
	turnID, err := chat.RelaySessionChatTurn(ctx, id, text, clientID, ports.MessageDeliveryOptions{})
	if err == nil {
		err = errors.Join(
			store.MarkTurnDispatching(ctx, turnID),
			store.MarkTurnProviderDeliveryAttempted(ctx, turnID),
			store.SettleTurnByID(ctx, turnID, domain.TurnStateFailed, "no answer", time.Now().UTC()),
		)
	}
	if err != nil {
		t.Errorf("seed attempted turn: %v", err)
	}
	return context.DeadlineExceeded
}

func newSleepingChatWorkers(t *testing.T) (*sqlite.Store, []domain.SessionRecord) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	store := sqlitetest.MustOpen(t)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	var workers []domain.SessionRecord
	for range 2 {
		root := t.TempDir()
		git := func(args ...string) string {
			cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.email=t@example.com", "-c", "user.name=T"}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		git("init")
		git("commit", "--allow-empty", "-m", "base")
		base := git("rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(root, "shared.go"), []byte("package shared\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		record, err := store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "shop", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
			Metadata:  domain.SessionMetadata{WorkspacePath: root, DiffBaseSHA: base},
			Activity:  domain.Activity{State: domain.ActivityIdle, LastActivityAt: now},
			CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if applied, err := store.SetSessionHibernated(ctx, record.ID, record.Revision, &now); err != nil || !applied {
			t.Fatalf("hibernate = %v, %v", applied, err)
		}
		if _, err := store.CreateConversation(ctx, "conversation-"+string(record.ID), domain.ConversationScopeSession, "shop", record.ID, now); err != nil {
			t.Fatal(err)
		}
		workers = append(workers, record)
	}
	return store, workers
}

func daemonChat(store *sqlite.Store) chatLauncher {
	return chatLauncher{svc: chatsvc.New(chatsvc.Options{Store: store, Sessions: store, NewID: uuid.NewString})}
}

func TestSemanticDeliveryIsConfirmedThroughTheDaemonChatLauncher(t *testing.T) {
	for _, tc := range []struct {
		name string
		send chatRelayFault
		want error
	}{
		{"accepted", replyLostAfterAccept, nil},
		{"rejected", neverReachedTheChat, sessionmanager.ErrSemanticDeliveryRejected},
		{"still unknown", noAnswerFromTheProvider, sessionmanager.ErrDeliveryUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := ports.WithParked(context.Background())
			store, workers := newSleepingChatWorkers(t)
			chat := daemonChat(store)
			manager := sessionmanager.New(sessionmanager.Deps{Store: store, Chat: chat, Logger: slog.New(slog.DiscardHandler)})
			_ = tc.send(ctx, t, store, chat, workers[0].ID, "coordinate", "collision:1")

			if err := manager.ConfirmSemantic(ctx, workers[0].ID, "coordinate", "collision:1"); !errors.Is(err, tc.want) {
				t.Fatalf("ConfirmSemantic() = %v, want %v", err, tc.want)
			}
		})
	}
}

type faultyRelay struct {
	chatLauncher
	t         *testing.T
	store     *sqlite.Store
	recipient domain.SessionID
	fault     chatRelayFault
	always    bool
	running   bool
	mu        sync.Mutex
	clientIDs []string
}

func (c *faultyRelay) RelaySessionChatTurnState(ctx context.Context, id domain.SessionID, text, clientID string, options ports.MessageDeliveryOptions) (string, domain.TurnState, error) {
	if id != c.recipient {
		return c.chatLauncher.RelaySessionChatTurnState(ports.WithParked(ctx), id, text, clientID, options)
	}
	c.mu.Lock()
	c.clientIDs = append(c.clientIDs, clientID)
	first := len(c.clientIDs) == 1
	c.mu.Unlock()
	// A parked message only queues, so a running chat gets it as it is.
	if !c.running {
		ctx = ports.WithParked(ctx)
	}
	if c.fault != nil && (first || c.always) {
		return "", "", c.fault(ctx, c.t, c.store, c.chatLauncher, id, text, clientID)
	}
	return c.chatLauncher.RelaySessionChatTurnState(ctx, id, text, clientID, options)
}

func (c *faultyRelay) sends() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.clientIDs)
}

type refusingDriver struct{}

func (refusingDriver) Driver(domain.AgentHarness) (ports.ChatDriver, error) {
	return refusingDriver{}, nil
}
func (refusingDriver) SupportsChat(domain.AgentHarness) bool { return true }
func (refusingDriver) Harness() domain.AgentHarness          { return domain.HarnessCodex }
func (refusingDriver) Probe(context.Context) (ports.ChatCapabilities, error) {
	return ports.ChatCapabilities{
		ports.ChatCapabilityStreaming: true, ports.ChatCapabilityApprovals: true,
		ports.ChatCapabilityInterrupt: true, ports.ChatCapabilityResume: true,
	}, nil
}
func (refusingDriver) Start(context.Context, ports.ChatStartConfig) (ports.ChatConversation, error) {
	return &refusingConversation{events: make(chan ports.ChatEvent)}, nil
}
func (d refusingDriver) Resume(ctx context.Context, _ ports.ChatResumeConfig) (ports.ChatConversation, error) {
	return d.Start(ctx, ports.ChatStartConfig{})
}

// refusingConversation applies a turn's settings in SendTurn, as ACP does, and refuses them.
type refusingConversation struct {
	events chan ports.ChatEvent
	once   sync.Once
}

func (*refusingConversation) ProviderConversationID() string { return "provider-thread" }
func (*refusingConversation) Capabilities() ports.ChatCapabilities {
	return ports.ChatCapabilities{}
}
func (*refusingConversation) SendTurn(context.Context, ports.ChatUserMessage) (ports.ChatTurnRef, error) {
	return ports.ChatTurnRef{}, ports.ErrChatConfigOptionInvalid
}
func (*refusingConversation) StartDeferredTurn(string) error          { return nil }
func (*refusingConversation) DiscardDeferredTurn(string)              {}
func (*refusingConversation) Interrupt(context.Context, string) error { return nil }
func (c *refusingConversation) Events() <-chan ports.ChatEvent        { return c.events }
func (c *refusingConversation) Close() error                          { c.once.Do(func() { close(c.events) }); return nil }
func (*refusingConversation) ResolveRequest(context.Context, string, ports.ChatDecision) error {
	return nil
}

func startRefusingChat(t *testing.T, store *sqlite.Store, worker domain.SessionRecord) chatLauncher {
	t.Helper()
	ctx := context.Background()
	current, _, err := store.GetSession(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := store.SetSessionHibernated(ctx, worker.ID, current.Revision, nil); err != nil || !applied {
		t.Fatalf("wake = %v, %v", applied, err)
	}
	service := chatsvc.New(chatsvc.Options{Store: store, Sessions: store, NewID: uuid.NewString, Drivers: refusingDriver{}})
	t.Cleanup(func() { service.StopAll(context.Background()) })
	if _, err := service.StartChat(ctx, chatsvc.StartConfig{
		SessionID: worker.ID, ProjectID: worker.ProjectID, Harness: worker.Harness, WorkspacePath: worker.Metadata.WorkspacePath,
	}); err != nil {
		t.Fatal(err)
	}
	return chatLauncher{svc: service}
}

type gatedOverlapStore struct {
	*sqlite.Store
	passes chan struct{}
}

func (s gatedOverlapStore) ListProjectSessionOverlapNotices(ctx context.Context, project domain.ProjectID) ([]domain.SessionOverlapNotice, error) {
	select {
	case s.passes <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.Store.ListProjectSessionOverlapNotices(ctx, project)
}

func TestAnUncertainSameFilesNoticeToAChatSessionIsResolved(t *testing.T) {
	for _, tc := range []struct {
		name            string
		fault           chatRelayFault
		always, running bool
		sends, messages int
		recorded        bool
	}{
		{name: "accepted is recorded and not sent again", fault: replyLostAfterAccept, sends: 1, messages: 1, recorded: true},
		{name: "rejected is sent once more", fault: neverReachedTheChat, sends: 2, messages: 1, recorded: true},
		{name: "still unknown is not sent again", fault: noAnswerFromTheProvider, sends: 1, messages: 1},
		{name: "always rejected is sent twice in all", fault: neverReachedTheChat, always: true, sends: 2},
		{name: "a running chat that refuses it keeps two failed messages", running: true, sends: 2, messages: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, workers := newSleepingChatWorkers(t)
			recipient, peer := workers[0].ID, workers[1].ID
			chat := &faultyRelay{chatLauncher: daemonChat(store), t: t, store: store, recipient: recipient, fault: tc.fault, always: tc.always, running: tc.running}
			if tc.running {
				chat.chatLauncher = startRefusingChat(t, store, workers[0])
			}
			messenger := newModeAwareMessenger()
			messenger.Bind(sessionLifecycleMessenger{sessionLifecycle: sessionmanager.New(sessionmanager.Deps{
				Store: store, Chat: chat, Logger: slog.New(slog.DiscardHandler),
			})})
			passes := make(chan struct{})
			sessions := sessionsvc.NewWithDeps(sessionsvc.Deps{
				Store: gatedOverlapStore{Store: store, passes: passes}, OverlapNudger: lifecycle.New(store, messenger),
			})
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				sessions.RunProjectOverlapNoticeRadar(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-stopped
			})

			// A pass has finished once the next one has started.
			for pass := range 8 {
				if pass > 0 {
					sessions.SignalProjectOverlapRadar("shop")
				}
				select {
				case <-passes:
				case <-time.After(30 * time.Second):
					t.Fatalf("overlap pass %d did not start", pass+1)
				}
			}

			sends := chat.sends()
			if len(sends) != tc.sends || len(slices.Compact(slices.Sorted(slices.Values(sends)))) != tc.sends {
				t.Fatalf("sends to %s = %v, want %d under distinct ids", recipient, sends, tc.sends)
			}
			notices, err := store.ListProjectSessionOverlapNotices(context.Background(), "shop")
			if err != nil {
				t.Fatal(err)
			}
			recorded := slices.ContainsFunc(notices, func(n domain.SessionOverlapNotice) bool {
				return n.SessionID == recipient && n.PeerSessionID == peer
			})
			if recorded != tc.recorded {
				t.Fatalf("notice recorded = %v, want %v", recorded, tc.recorded)
			}
			messages, err := store.ConversationMessages(context.Background(), "conversation-"+string(recipient))
			if err != nil || len(messages) != tc.messages {
				t.Fatalf("messages = %d, %v, want %d", len(messages), err, tc.messages)
			}
		})
	}
}

func TestChatLauncherQueuedBriefNamesItsSenderAndStaysTheUsersTask(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := sqlitetest.MustOpenAt(t, dir)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "proj", Path: dir, RegisteredAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	session := func(kind domain.SessionKind, state domain.SessionProvisionState) domain.SessionRecord {
		created, err := store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "proj", Kind: kind, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat, ProvisionState: state,
		})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	orchestrator := session(domain.KindOrchestrator, domain.SessionProvisionReady)
	worker := session(domain.KindWorker, domain.SessionProvisionProvisioning)
	next := 0
	var launcher sessionmanager.ChatLauncher = chatLauncher{svc: chatsvc.New(chatsvc.Options{
		Store: store, Sessions: store,
		NewID: func() string { next++; return fmt.Sprintf("id-%d", next) },
	})}

	if _, err := launcher.QueueChatPrompt(ctx, worker.ID, "Fix the flaky login test", ports.PromptSender{SessionID: orchestrator.ID, UserTask: true}); err != nil {
		t.Fatalf("queue brief: %v", err)
	}
	conversation, err := store.ConversationForSession(ctx, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := store.NextQueuedTurn(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if queued.SenderSessionID != string(orchestrator.ID) || queued.SenderProjectID != "proj" {
		t.Fatalf("brief sender = %q in %q, want %q in proj", queued.SenderSessionID, queued.SenderProjectID, orchestrator.ID)
	}
	if !domain.UserSentMessage(queued.Origin, queued.SenderSessionID, queued.AuthoredByUser) {
		t.Fatal("an orchestrator's brief must still be delivered and queued as the user's task")
	}
}
