package store_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// An account move that lets the turn finish keeps what waits, also when the app
// quits during it.
func TestQuitKeepsTheQueueAnAccountMoveIsDraining(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	appendBranchPrompt(t, s, session, conversation, "generation-root", "limited", "finish this task")
	const refusal = "You've hit your session limit · resets 12pm (Asia/Calcutta)"
	mustNoError(t, s.SettleTurnByID(ctx, "turn-limited", domain.TurnStateFailed, refusal, testNow))
	// A person's message would release the hold, so the waiting one is automated.
	if _, err := s.AppendUserMessage(ctx, conversation.ID, session.ID, "generation-root", domain.ConversationMessage{
		ID: "message-held", Origin: domain.MessageOriginAutomation, Text: "and then this", ClientMessageID: "client-held",
	}, "turn-held", testNow); err != nil {
		t.Fatal(err)
	}
	_, created, err := s.CreateSessionInterfaceTransition(ctx, domain.SessionInterfaceTransition{
		ID: "move", SessionID: session.ID, SourceMode: domain.SessionModeChat, TargetMode: domain.SessionModeChat,
		Policy:        domain.SessionInterfaceTransitionDrain,
		HistoryPolicy: domain.SessionInterfaceTransitionHistoryStrict,
		Phase:         domain.SessionInterfaceTransitionRequested, TargetAccountID: "acct-b", CreatedAt: testNow, UpdatedAt: testNow,
	})
	if err != nil || !created {
		t.Fatalf("transition: created=%v err=%v", created, err)
	}

	if owned, err := s.CleanupOwnedControllerWorkForQuit(ctx, session.ID, conversation.ID, "generation-root", testNow); err != nil || !owned {
		t.Fatalf("quit cleanup = %v, %v", owned, err)
	}

	if turn, err := s.TurnByID(ctx, "turn-held"); err != nil || turn.State != domain.TurnStateQueued {
		t.Fatalf("held turn = %q, %v; want it still queued", turn.State, err)
	}
}
