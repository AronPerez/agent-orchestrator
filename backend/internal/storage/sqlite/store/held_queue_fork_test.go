package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestLastPromptedTurnFailedReadsTheLastPromptToEndOnTheActiveBranch(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	rootBranch := conversation.ActiveBranchID
	want := func(want bool, when string) {
		t.Helper()
		if got, err := s.LastPromptedTurnFailed(ctx, conversation.ID); err != nil || got != want {
			t.Fatalf("%s: failed = %v, %v, want %v", when, got, err, want)
		}
	}
	settle := func(turnID string, state domain.TurnState, after time.Duration) {
		t.Helper()
		if err := s.SettleTurnByID(ctx, turnID, state, "", testNow.Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	want(false, "empty chat")
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "A")
	appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "B")
	want(false, "nothing ran")
	// B went ahead of A, so A is the one that ended last.
	settle("turn-b", domain.TurnStateCompleted, time.Minute)
	settle("turn-a", domain.TurnStateFailed, 2*time.Minute)
	want(true, "the last to end failed")
	appendBranchPrompt(t, s, session, conversation, "generation-root", "c", "C")
	want(true, "a message waits behind it")
	settle("turn-c", domain.TurnStateCompleted, 3*time.Minute)
	want(false, "a later one completed")

	child := domain.ConversationBranch{
		ID: "held-child", ConversationID: conversation.ID, SessionID: session.ID,
		ProviderConversationID: "thread-held-child", ParentBranchID: rootBranch,
		ForkAfterTurnID: "turn-b", ForkAfterSequence: 2,
	}
	if err := s.CreateConversationBranch(ctx, child, testNow); err != nil {
		t.Fatal(err)
	}
	activateTestBranch(t, s, session, conversation, child.ID, child.ProviderConversationID, "generation-child")
	want(true, "a branch cut before the completed one")
	appendBranchPrompt(t, s, session, conversation, "generation-child", "d", "D")
	settle("turn-d", domain.TurnStateCompleted, 4*time.Minute)
	want(false, "completed on the branch")
}
