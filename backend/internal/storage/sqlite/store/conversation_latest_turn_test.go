package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestLatestConversationTurnUsesRowOrderAndSkipsRollback(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	if _, err := s.LatestConversationTurn(ctx, conversation.ID); !errors.Is(err, domain.ErrNoConversationTurn) {
		t.Fatalf("empty conversation: %v", err)
	}
	// Both prompts share RequestedAt; SQLite row order must decide the latest.
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "A")
	appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "B")
	turn, err := s.LatestConversationTurn(ctx, conversation.ID)
	if err != nil || turn.ID != "turn-b" || turn.State != domain.TurnStateQueued {
		t.Fatalf("latest same-time turn: %+v, %v", turn, err)
	}
	if _, err := s.RollbackTurns(ctx, conversation.ID, "turn-b", testNow); err != nil {
		t.Fatal(err)
	}
	turn, err = s.LatestConversationTurn(ctx, conversation.ID)
	if err != nil || turn.ID != "turn-a" {
		t.Fatalf("latest after rollback: %+v, %v", turn, err)
	}
}

func TestLatestConversationTurnFollowsActiveBranchAndNestedCutoffs(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "A")
	appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "B")
	child := domain.ConversationBranch{
		ID: "latest-child", ConversationID: conversation.ID, SessionID: session.ID,
		ProviderConversationID: "thread-latest-child", ParentBranchID: conversation.ActiveBranchID,
		ForkAfterTurnID: "turn-a", ReplacedTurnID: "turn-b", ForkAfterSequence: 1,
	}
	if err := s.CreateConversationBranch(ctx, child, testNow); err != nil {
		t.Fatal(err)
	}
	activateTestBranch(t, s, session, conversation, child.ID, child.ProviderConversationID, "generation-child")
	turn, err := s.LatestConversationTurn(ctx, conversation.ID)
	if err != nil || turn.ID != "turn-a" {
		t.Fatalf("active lineage leaked replaced root turn: %+v, %v", turn, err)
	}
	appendBranchPrompt(t, s, session, conversation, "generation-child", "child", "Child prompt")
	turn, err = s.LatestConversationTurn(ctx, conversation.ID)
	if err != nil || turn.ID != "turn-child" {
		t.Fatalf("latest child turn: %+v, %v", turn, err)
	}
	// A narrower nested cutoff must hide every turn on both ancestor branches.
	nested := domain.ConversationBranch{
		ID: "latest-nested", ConversationID: conversation.ID, SessionID: session.ID,
		ProviderConversationID: "thread-latest-nested", ParentBranchID: child.ID,
		ReplacedTurnID: "turn-a", ForkAfterSequence: 0,
	}
	if err := s.CreateConversationBranch(ctx, nested, testNow); err != nil {
		t.Fatal(err)
	}
	activateTestBranch(t, s, session, conversation, nested.ID, nested.ProviderConversationID, "generation-nested")
	if _, err := s.LatestConversationTurn(ctx, conversation.ID); !errors.Is(err, domain.ErrNoConversationTurn) {
		t.Fatalf("nested cutoff leaked an ancestor turn: %v", err)
	}
}

func TestListLatestTurnOutcomesReadsInterruption(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	interrupted := func() bool {
		t.Helper()
		got, err := s.ListLatestTurnOutcomes(ctx, []domain.SessionID{session.ID, "missing"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["missing"]; ok {
			t.Fatal("a session without a conversation reported an outcome")
		}
		return got[session.ID].Interrupted
	}
	if interrupted() {
		t.Fatal("empty conversation reported as interrupted")
	}
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "A")
	if err := s.SettleTurnByID(ctx, "turn-a", domain.TurnStateInterrupted, "", testNow); err != nil {
		t.Fatal(err)
	}
	if !interrupted() {
		t.Fatal("interrupted latest turn not reported")
	}
	// A prompt the user queued and then withdrew does not end the interruption.
	appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "B")
	if err := s.CancelQueuedTurnByID(ctx, conversation.ID, "turn-b", testNow); err != nil {
		t.Fatal(err)
	}
	if !interrupted() {
		t.Fatal("withdrawn queued turn cleared the interruption")
	}
	// The next real turn supersedes it.
	appendBranchPrompt(t, s, session, conversation, "generation-root", "c", "C")
	if interrupted() {
		t.Fatal("a newer turn still reported as interrupted")
	}
}

func TestListLatestTurnOutcomesReadsLatestFailure(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	const refusal = "The 'gpt-daybreak-blue-latest' model is not supported when using Codex with a ChatGPT account."
	failure := func() (domain.SessionTurnFailure, bool) {
		t.Helper()
		got, err := s.ListLatestTurnOutcomes(ctx, []domain.SessionID{session.ID, "missing"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["missing"]; ok {
			t.Fatal("a session without a conversation reported an outcome")
		}
		if got[session.ID].Failure == nil {
			return domain.SessionTurnFailure{}, false
		}
		return *got[session.ID].Failure, true
	}
	if _, ok := failure(); ok {
		t.Fatal("empty conversation reported a failure")
	}
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "A")
	if err := s.BindTurnToProvider(ctx, "turn-a", "provider-a", testNow); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleTurnWithFailureCode(ctx, conversation.ID, "provider-a", domain.TurnStateFailed, refusal,
		domain.ConversationFailureModelUnavailable, time.Time{}, testNow); err != nil {
		t.Fatal(err)
	}
	got, ok := failure()
	if !ok || got.TurnID != "turn-a" || got.Error != refusal || got.FailureCode != domain.ConversationFailureModelUnavailable ||
		got.Summary != "The model is not available on this account" || got.UsageLimited || got.FailedAt == nil {
		t.Fatalf("failure = %+v, %v", got, ok)
	}
	// Work queued behind the failure is held by it, so the failure still stands.
	appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "B")
	if _, ok := failure(); !ok {
		t.Fatal("a queued turn hid the failure that holds it")
	}
	// A turn that starts supersedes the failure.
	if err := s.BindTurnToProvider(ctx, "turn-b", "provider-b", testNow); err != nil {
		t.Fatal(err)
	}
	if _, ok := failure(); ok {
		t.Fatal("a newer running turn still reported the old failure")
	}
	// A credits refusal is a usage limit.
	if err := s.SettleTurnWithFailureCode(ctx, conversation.ID, "provider-b", domain.TurnStateFailed,
		"Your workspace is out of credits. Ask your workspace owner to refill in order to continue.", "", time.Time{}, testNow); err != nil {
		t.Fatal(err)
	}
	if got, ok := failure(); !ok || got.TurnID != "turn-b" || !got.UsageLimited || got.Summary != "The account is out of usage or credits" {
		t.Fatalf("credits failure = %+v, %v", got, ok)
	}
}
