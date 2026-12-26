package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// Worker reports riding on a queued message stay on it through edits, once,
// whether the editor sends them back or only what was typed.
func TestEditingAQueuedMessageKeepsItsHiddenBlock(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	record, _, err := h.st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	record.Kind = domain.KindOrchestrator
	if err := h.st.UpdateSession(ctx, record); err != nil {
		t.Fatal(err)
	}
	send := func(id, text string) domain.ConversationTurn {
		t.Helper()
		turn, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: text, ClientMessageID: id, Origin: domain.MessageOriginHuman})
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}
	running := send("work", "work")
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: running.ProviderTurnID})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		turn, ok := turnByID(s, running.ID)
		return ok && turn.State == domain.TurnStateRunning
	})
	conversation, err := h.st.ConversationForSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(turn, text string) error {
		return h.svc.EditQueuedTurn(ctx, testSession, turn, chatsvc.QueuedMessageEdit{Text: text})
	}
	stored := func(turn string) string {
		t.Helper()
		message, err := h.st.QueuedTurnMessage(ctx, conversation.ID, turn)
		if err != nil {
			t.Fatal(err)
		}
		return message.Text
	}

	worker := otherSession(t, h.st, "Builder", domain.SessionModeChat)
	now := time.Now().UTC()
	if _, err := h.st.CreateReport(ctx, domain.ReportRecord{
		ID: "report-1", SessionID: worker, ProjectID: testProject, State: domain.ReportCheckpoint, Note: "tests pass",
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	h.svc.SetReportCoordinator(reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: h.st}))
	queued := send("queued", "fix it")
	block, ok := strings.CutPrefix(stored(queued.ID), "fix it")
	if !ok || !strings.Contains(block, "tests pass") {
		t.Fatalf("queued message = %q, want the report under what was typed", stored(queued.ID))
	}
	// A message with no block keeps a look-alike the person typed themselves.
	plain := send("plain", "and this")
	const lookAlike = "quote:\n\n<ao-worker-reports>\nmine\n</ao-worker-reports>"
	if err := edit(plain.ID, lookAlike); err != nil || stored(plain.ID) != lookAlike {
		t.Fatalf("edit = %v, stored %q", err, stored(plain.ID))
	}

	for _, tc := range []struct{ name, sent, typed string }{
		{"typed text only", "fix the parser", "fix the parser"},
		{"edited again, block sent back", "fix the parser first" + block, "fix the parser first"},
		{"edited once more", "fix the parser, then the docs", "fix the parser, then the docs"},
	} {
		if err := edit(queued.ID, tc.sent); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := stored(queued.ID); got != tc.typed+block {
			t.Fatalf("%s: stored %q", tc.name, got)
		}
	}
	if err := edit(queued.ID, block); !errors.Is(err, chatsvc.ErrQueuedTurnTextRequired) {
		t.Errorf("emptying the typed text = %v, want it refused", err)
	}

	// Alone in the queue, so what the agent gets is this message's text.
	if err := h.svc.CancelQueuedTurn(ctx, testSession, plain.ID); err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: running.ProviderTurnID, TurnState: domain.TurnStateCompleted})
	h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(h.conv.sentTexts()) > 1 })
	if got := h.conv.sentTexts()[1]; got != "fix the parser, then the docs"+block {
		t.Errorf("the agent is sent %q", got)
	}
}
