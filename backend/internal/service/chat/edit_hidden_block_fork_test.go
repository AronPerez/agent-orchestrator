package chat_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// Worker reports stay on a sent message through an edit, once: the edit starts
// from before the turn that delivered them.
func TestEditingASentMessageKeepsItsHiddenBlock(t *testing.T) {
	const block = "\n\n<ao-worker-reports>\ntests pass\n</ao-worker-reports>"
	h, _, driver := newEditHarness(t, true)
	ctx := context.Background()
	first := completeTurn(t, h, "A", "provider-turn-1")
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Messages) == 2 })
	target := completeTurn(t, h, "fix it"+block, "provider-turn-2")
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Messages) == 4 })

	for i, tc := range []struct {
		name, sent, want string
		plain            bool
	}{
		{name: "typed text only", sent: "fix the parser", want: "fix the parser" + block},
		{name: "edited again, block sent back", sent: "fix the parser first" + block, want: "fix the parser first" + block},
		{name: "edited once more", sent: "then the docs", want: "then the docs" + block},
		{name: "a message that carried nothing", sent: "A again", want: "A again", plain: true},
	} {
		if tc.plain {
			target = first
		}
		request := ports.ChatUserMessage{Text: tc.sent, ClientMessageID: fmt.Sprintf("edit-%d", i), Origin: domain.MessageOriginHuman}
		edited, err := h.svc.EditMessage(ctx, testSession, target, request)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		driver.mu.Lock()
		agent := driver.fresh
		driver.mu.Unlock()
		sent := agent.sentMessages()
		if got := sent[len(sent)-1].Text; got != tc.want {
			t.Fatalf("%s: the agent is sent %q", tc.name, got)
		}
		// A retry of the same request is still the same delivery.
		if again, err := h.svc.EditMessage(ctx, testSession, target, request); err != nil || again.Turn.ID != edited.Turn.ID {
			t.Fatalf("%s: retry = %q, %v, want %q", tc.name, again.Turn.ID, err, edited.Turn.ID)
		}
		agent.emit(
			ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: edited.Turn.ProviderTurnID},
			ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: edited.Turn.ProviderTurnID, TurnState: domain.TurnStateCompleted},
		)
		h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			turn, ok := turnByID(s, edited.Turn.ID)
			return ok && turn.State.Terminal()
		})
		target = edited.Turn.ID
	}
}
