package chat_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// The user's follow-ups belong to a project, so the chat steered here is the
// project orchestrator's, with a turn of the user's running.
func orchestratorSteerHarness(t *testing.T) (*harness, *steerRecorder) {
	t.Helper()
	provider := newSteerRecorder()
	h := newHarnessInWorkspace(t, provider, func(st *store.Store) chatsvc.Store { return st },
		domain.HarnessClaudeCode, t.TempDir(), func(cfg *chatsvc.StartConfig) { cfg.Kind = domain.KindOrchestrator })
	if _, err := h.svc.Send(context.Background(), testSession, ports.ChatUserMessage{
		Text: "do the long thing", ClientMessageID: "turn-1", Origin: domain.MessageOriginHuman,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	// Steering is refused for a turn the provider has not announced.
	provider.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	return h, provider
}

// Follow-ups with the user read from the chat when the user last replied, so what
// each way of adding to a running turn leaves behind has to say so.
func TestWhenTheUserLastRepliedCountsWhatTheyAddToARunningTurn(t *testing.T) {
	ctx := context.Background()
	fromUser := func(clientID string) ports.ChatUserMessage {
		return ports.ChatUserMessage{Text: "yes, go on", ClientMessageID: clientID, Origin: domain.MessageOriginHuman}
	}
	lastReplied := func(t *testing.T, h *harness) time.Time {
		t.Helper()
		at, _, err := h.st.LatestUserReplyAt(ctx, testProject)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	queue := func(t *testing.T, h *harness, msg ports.ChatUserMessage) string {
		t.Helper()
		turn, err := h.svc.Send(ctx, testSession, msg)
		if err != nil {
			t.Fatal(err)
		}
		return turn.ID
	}
	steer := func(t *testing.T, h *harness, msg ports.ChatUserMessage) {
		t.Helper()
		if _, err := h.svc.Steer(ctx, testSession, msg); err != nil {
			t.Fatal(err)
		}
	}

	added := map[string]func(t *testing.T, h *harness){
		"without a message id": func(t *testing.T, h *harness) { steer(t, h, fromUser("")) },
		"with a message id":    func(t *testing.T, h *harness) { steer(t, h, fromUser("steer-1")) },
	}
	for _, id := range []string{"", "steer-1"} {
		added["taking queued messages along, id "+id] = func(t *testing.T, h *harness) {
			queue(t, h, ports.ChatUserMessage{Text: "news", ClientMessageID: "queued-1", Origin: domain.MessageOriginAutomation})
			h.advance(time.Minute)
			steer(t, h, fromUser(id))
		}
	}
	for name, add := range added {
		t.Run(name, func(t *testing.T) {
			h, _ := orchestratorSteerHarness(t)
			h.advance(time.Minute)

			add(t, h)

			if got := lastReplied(t, h); !got.Equal(h.now()) {
				t.Errorf("last replied = %v, want %v", got, h.now())
			}
		})
	}

	t.Run("a queued message sent along later keeps the time it was written", func(t *testing.T) {
		h, _ := orchestratorSteerHarness(t)
		h.advance(time.Minute)
		turn := queue(t, h, fromUser("queued-1"))
		written := h.now()
		h.advance(time.Minute)

		if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, turn); err != nil {
			t.Fatal(err)
		}

		if got := lastReplied(t, h); !got.Equal(written) {
			t.Errorf("last replied = %v, want %v", got, written)
		}
	})

	refused := func(clientID string) func(t *testing.T, h *harness, provider *steerRecorder) {
		return func(t *testing.T, h *harness, provider *steerRecorder) {
			provider.failWith(ports.ErrChatNoSteerableTurn)
			if _, err := h.svc.Steer(ctx, testSession, fromUser(clientID)); err == nil {
				t.Fatal("steer accepted, want it refused")
			}
		}
	}
	notReplies := map[string]func(t *testing.T, h *harness, provider *steerRecorder){
		"refused, without a message id": refused(""),
		"refused, with a message id":    refused("steer-1"),
		"another session's": func(t *testing.T, h *harness, _ *steerRecorder) {
			msg := fromUser("steer-1")
			msg.SenderSessionID = "sender-1"
			steer(t, h, msg)
		},
		"AO's": func(t *testing.T, h *harness, _ *steerRecorder) {
			msg := fromUser("steer-1")
			msg.Origin = domain.MessageOriginAutomation
			steer(t, h, msg)
		},
	}
	for name, add := range notReplies {
		t.Run(name+" is not a reply", func(t *testing.T) {
			h, provider := orchestratorSteerHarness(t)
			before := lastReplied(t, h)
			if before.IsZero() {
				t.Fatal("the message that started the turn is not counted")
			}
			h.advance(time.Minute)

			add(t, h, provider)

			if got := lastReplied(t, h); !got.Equal(before) {
				t.Errorf("last replied = %v, want it still %v", got, before)
			}
		})
	}
}
