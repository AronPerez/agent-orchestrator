package chat_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// A failed primary turn stops the session: it holds the queue and nothing
// retries it. It must leave the session waiting on someone, with a fixed reason
// for the notification, instead of reading as idle. Session agent-orchestrator-49
// (Codex refusing a config.toml default model the account does not offer) showed
// idle, with no turns, no error and no alert.
func TestFailedPrimaryTurnWaitsForInputWithItsReason(t *testing.T) {
	const refusal = "The 'gpt-daybreak-blue-latest' model is not supported when using Codex with a ChatGPT account."
	for _, tc := range []struct {
		name        string
		err         error
		wantState   domain.ActivityState
		wantEvent   string
		wantSummary string
		wantCode    domain.ConversationFailureCode
	}{
		{
			name:        "session-49 model refusal",
			err:         ports.NewChatProviderFailure(refusal, "Choose another model.", ports.ErrChatModelUnavailable),
			wantState:   domain.ActivityWaitingInput,
			wantEvent:   domain.ChatTurnFailedEvent,
			wantSummary: "The model is not available on this account",
			wantCode:    domain.ConversationFailureModelUnavailable,
		},
		{
			// Usage-limit auto-resume refuses a session waiting on input, so a
			// quota refusal stays idle; the session read reports the failure.
			// The event still says the turn failed, which the webhook reports.
			name:      "Codex workspace out of credits stays resumable",
			err:       ports.NewChatProviderFailure("Your workspace is out of credits. Ask your workspace owner to refill in order to continue.", "", nil),
			wantState: domain.ActivityIdle,
			wantEvent: domain.ChatTurnFailedEvent,
		},
		{
			name:        "other provider error",
			err:         fmt.Errorf("ACP session/prompt: upstream idle timeout exceeded"),
			wantState:   domain.ActivityWaitingInput,
			wantEvent:   domain.ChatTurnFailedEvent,
			wantSummary: "The provider returned an error",
		},
		{
			name:      "refused login keeps its sign-in recovery",
			err:       ports.NewChatProviderFailure("unauthorized", "", ports.ErrChatAuthRequired),
			wantState: domain.ActivityWaitingInput,
			wantEvent: "chat.account.reauth",
			wantCode:  domain.ConversationFailureAuthRequired,
		},
		{
			// The watchdog releases the queue, so the session goes on by itself.
			name:      "watchdog stall stays idle",
			err:       fmt.Errorf("ACP session/prompt: %w", ports.ErrChatPromptStalled),
			wantState: domain.ActivityIdle,
			wantEvent: domain.ChatTurnFailedEvent,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if _, err := h.svc.Send(context.Background(), testSession, ports.ChatUserMessage{
				Text: "run the eval", ClientMessageID: "c1", Origin: domain.MessageOriginHuman,
			}); err != nil {
				t.Fatalf("send: %v", err)
			}
			h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
			h.conv.emit(ports.ChatEvent{
				Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
				TurnState: domain.TurnStateFailed, Err: tc.err,
			})
			snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				return turnStateByText(t, s)["run the eval"] == domain.TurnStateFailed
			})
			awaitActivityEvent(t, h.activity, tc.wantEvent, tc.wantState)

			for _, signal := range h.activity.snapshot() {
				if signal.Event == tc.wantEvent && signal.TurnFailure != tc.wantSummary {
					t.Fatalf("summary = %q, want %q", signal.TurnFailure, tc.wantSummary)
				}
				if tc.wantState != domain.ActivityIdle && signal.State == domain.ActivityIdle {
					t.Fatalf("a failed turn reported the session idle: %+v", h.activity.snapshot())
				}
			}
			for _, turn := range snapshot.Turns {
				if turn.ProviderTurnID == "provider-turn-1" && turn.FailureCode != tc.wantCode {
					t.Fatalf("failure code = %q, want %q", turn.FailureCode, tc.wantCode)
				}
			}
		})
	}
}
