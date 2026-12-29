package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestLastPromptedTurnHoldsQueueReadsTheLastPromptToEndOnTheActiveBranch(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	rootBranch := conversation.ActiveBranchID
	want := func(want bool, when string) {
		t.Helper()
		if got, err := s.LastPromptedTurnHoldsQueue(ctx, conversation.ID); err != nil || got != want {
			t.Fatalf("%s: holds = %v, %v, want %v", when, got, err, want)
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
	for i, state := range []domain.TurnState{domain.TurnStateRecovered, domain.TurnStateInterrupted} {
		id := string(state)
		appendBranchPrompt(t, s, session, conversation, "generation-root", id, id)
		settle("turn-"+id, state, 3*time.Minute+time.Duration(i+1)*time.Second)
		want(true, "the last to end was "+id)
	}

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

func TestHoldReportBatchKeepsLaterReportsOut(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "ao")
	session, err := s.CreateSession(ctx, sampleRecord("ao"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	lane := domain.ReportLane{ProjectID: "ao"}
	create := func(id string, at time.Time) {
		t.Helper()
		if _, err := s.CreateReport(ctx, domain.ReportRecord{
			ID: id, Message: id, SessionID: session.ID, ProjectID: "ao", CreatedAt: at, AvailableAt: at,
			DeliveryState: domain.ReportPending, RepeatCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(token, wantID, wantBatch string) {
		t.Helper()
		got, err := s.ClaimPendingReportBatch(ctx, lane, token, now)
		if err != nil || len(got) != 1 || got[0].ID != wantID || got[0].DeliveryBatchID != wantBatch {
			t.Fatalf("claim %s = %+v, %v, want %s in %s", token, got, err, wantID, wantBatch)
		}
	}
	hold := func(token string, want int) {
		t.Helper()
		if n, err := s.HoldReportBatch(ctx, "ao", token, now.Add(time.Minute), "messages held"); err != nil || n != want {
			t.Fatalf("hold %s = %d, %v, want %d", token, n, err, want)
		}
	}
	create("waits", now)
	claim("t1", "waits", "report-batch:waits")
	hold("another", 0)
	hold("t1", 1)
	claim("t2", "waits", "report-batch:waits:held")
	hold("t2", 1)
	create("later", now)
	claim("t3", "later", "report-batch:later")
	claim("t4", "waits", "report-batch:waits:held")
}
