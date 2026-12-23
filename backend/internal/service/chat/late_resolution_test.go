package chat_test

import (
	"context"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// Stop can end a turn before the provider reports its open request closed.
func TestRequestResolutionReportsActiveOnlyWhileWorkRemains(t *testing.T) {
	started := ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1", ProviderConversationID: "thread-1"}
	ended := ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", ProviderConversationID: "thread-1", TurnState: domain.TurnStateInterrupted}
	question := ports.ChatEvent{Kind: ports.ChatEventInputRequested, ProviderTurnID: "provider-turn-1", RequestID: "r1",
		Input: &ports.ChatInputRequest{Mode: ports.ChatInputModeForm, Message: "Which?"}}
	answered := ports.ChatEvent{Kind: ports.ChatEventInputResolved, RequestID: "r1"}
	approval := ports.ChatEvent{Kind: ports.ChatEventApprovalRequested, ProviderTurnID: "provider-turn-1", RequestID: "r1", ProviderItemID: "r1", Summary: "Edit file"}
	approved := ports.ChatEvent{Kind: ports.ChatEventApprovalResolved, RequestID: "r1"}
	between := question
	between.ProviderTurnID = ""
	childQuestion := question
	childQuestion.ProviderTurnID = "provider-child-1"
	childQuestion.ProviderConversationID = "child-thread-1"

	for _, tc := range []struct {
		name   string
		child  bool
		events []ports.ChatEvent
		want   domain.ActivityState
	}{
		{name: "question closed after its turn ended", events: []ports.ChatEvent{question, ended, answered}, want: domain.ActivityIdle},
		{name: "approval closed after its turn ended", events: []ports.ChatEvent{approval, ended, approved}, want: domain.ActivityIdle},
		{name: "question answered during the turn", events: []ports.ChatEvent{question, answered}, want: domain.ActivityActive},
		{name: "question asked between turns", events: []ports.ChatEvent{ended, between, answered}, want: domain.ActivityActive},
		{name: "child turn still running", child: true, events: []ports.ChatEvent{childQuestion, ended, answered}, want: domain.ActivityActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.child {
				startCodexParentWithChild(t, h)
			} else {
				if _, err := h.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: "go", ClientMessageID: "c1"}); err != nil {
					t.Fatalf("Send: %v", err)
				}
				h.conv.emit(started)
			}
			h.conv.emit(tc.events...)
			h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventMessageCompleted, ProviderTurnID: "provider-turn-1", ProviderItemID: "last", Text: "last"})
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				return slices.ContainsFunc(s.Messages, func(m domain.ConversationMessage) bool { return m.ProviderItemID == "last" })
			})
			signals := h.activity.snapshot()
			if got := signals[len(signals)-1].State; got != tc.want {
				t.Fatalf("session = %q, want %q: %+v", got, tc.want, signals)
			}
		})
	}
}

func TestQuestionClosedAfterAReconciledStopLeavesSessionIdle(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := h.st.AdoptProviderTurn(ctx, h.ctrl.ConversationID(), testSession,
		h.ctrl.Generation(), "stale-turn-id", "stale-running-turn", h.now()); err != nil {
		t.Fatalf("AdoptProviderTurn: %v", err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventInputRequested, ProviderTurnID: "stale-running-turn", RequestID: "r1",
		Input: &ports.ChatInputRequest{Mode: ports.ChatInputModeForm, Message: "Which?"}})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Activities) == 1 })

	if err := h.svc.Interrupt(ctx, testSession); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	h.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventInputResolved, RequestID: "r1"},
		ports.ChatEvent{Kind: ports.ChatEventMessageCompleted, ProviderTurnID: "stale-running-turn", ProviderItemID: "last", Text: "last"},
	)
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return slices.ContainsFunc(s.Messages, func(m domain.ConversationMessage) bool { return m.ProviderItemID == "last" })
	})
	signals := h.activity.snapshot()
	if got := signals[len(signals)-1].State; got != domain.ActivityIdle {
		t.Fatalf("session = %q, want idle: %+v", got, signals)
	}
}
