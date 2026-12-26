package chat_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

// slowStopConversation still has something to read however long its close waits.
type slowStopConversation struct {
	detachingConversation
	closed *atomic.Int32
}

func (c slowStopConversation) CloseDrained(ctx context.Context) error {
	<-ctx.Done()
	return c.Close()
}

func (c slowStopConversation) Close() error {
	c.closed.Add(1)
	return c.fakeConversation.Close()
}

// Chats close one after another within one shutdown limit, so many slow ones
// must not use it up.
func TestStopAllLimitsTheWaitForAllChatsTogether(t *testing.T) {
	openStore(t) // builds the database other tests copy under the real clock
	synctest.Test(t, func(t *testing.T) {
		const chats = 8
		st := openStore(t)
		var closed, nextID atomic.Int32
		svc := chatsvc.New(chatsvc.Options{
			Store: st, Sessions: st, Log: slog.New(slog.DiscardHandler),
			NewID: func() string { return fmt.Sprintf("slow-stop-%d", nextID.Add(1)) },
			Drivers: fakeRegistry{driver: fakeDriver{start: func(cfg ports.ChatStartConfig) (ports.ChatConversation, error) {
				conv := newFakeConversation()
				conv.providerConversationID = "thread-" + string(cfg.SessionID)
				return slowStopConversation{detachingConversation{conv}, &closed}, nil
			}}},
		})
		for range chats {
			session, err := st.CreateSession(t.Context(), domain.SessionRecord{
				ProjectID: testProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex,
				Mode: domain.SessionModeChat, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Start(t.Context(), chatsvc.StartConfig{
				SessionID: session.ID, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
			}); err != nil {
				t.Fatal(err)
			}
		}
		began := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		svc.StopAll(ctx)
		if took := time.Since(began); took != 2*time.Second {
			t.Errorf("stopping %d slow chats took %v, want 2s", chats, took)
		}
		if got := closed.Load(); got != chats {
			t.Errorf("closed chats = %d, want %d", got, chats)
		}
	})
}
