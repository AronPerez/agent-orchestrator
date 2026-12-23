package daemon

import (
	"context"
	"errors"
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

type faultyFirstRelay struct {
	chatLauncher
	t         *testing.T
	store     *sqlite.Store
	recipient domain.SessionID
	fault     chatRelayFault
	mu        sync.Mutex
	clientIDs []string
}

func (c *faultyFirstRelay) RelaySessionChatTurn(ctx context.Context, id domain.SessionID, text, clientID string, options ports.MessageDeliveryOptions) (string, error) {
	ctx = ports.WithParked(ctx)
	if id == c.recipient {
		c.mu.Lock()
		c.clientIDs = append(c.clientIDs, clientID)
		first := len(c.clientIDs) == 1
		c.mu.Unlock()
		if first {
			return "", c.fault(ctx, c.t, c.store, c.chatLauncher, id, text, clientID)
		}
	}
	return c.chatLauncher.RelaySessionChatTurn(ctx, id, text, clientID, options)
}

func (c *faultyFirstRelay) sends() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.clientIDs)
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
		name     string
		first    chatRelayFault
		sends    int
		recorded bool
	}{
		{"accepted is recorded and not sent again", replyLostAfterAccept, 1, true},
		{"rejected is sent once more", neverReachedTheChat, 2, true},
		{"still unknown is not sent again", noAnswerFromTheProvider, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, workers := newSleepingChatWorkers(t)
			recipient, peer := workers[0].ID, workers[1].ID
			chat := &faultyFirstRelay{chatLauncher: daemonChat(store), t: t, store: store, recipient: recipient, fault: tc.first}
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
			for pass := range 5 {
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
			if err != nil || len(messages) != 1 {
				t.Fatalf("messages = %d, %v, want the notice in the chat once", len(messages), err)
			}
		})
	}
}
