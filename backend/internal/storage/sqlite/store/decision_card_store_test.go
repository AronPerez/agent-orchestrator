package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func upsertDecisionCard(t *testing.T, s *sqlite.Store, conversation, callID string, at time.Time) {
	t.Helper()
	if err := s.UpsertActivity(context.Background(), conversation, "", domain.ConversationActivity{
		ID: "card-" + callID, Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending,
		Summary: "Decision needed", Detail: []byte(`{"inputMode":"form"}`), RequestID: domain.DecisionCardRequestID(callID),
	}, at); err != nil {
		t.Fatalf("upsert card %s: %v", callID, err)
	}
}

func upsertAgentQuestion(t *testing.T, s *sqlite.Store, conversation, requestID string, at time.Time) {
	t.Helper()
	if err := s.UpsertActivity(context.Background(), conversation, "", domain.ConversationActivity{
		ID: "question-" + requestID, Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending,
		Summary: "Which branch?", Detail: []byte(`{"inputMode":"form"}`), RequestID: requestID,
	}, at); err != nil {
		t.Fatalf("upsert question %s: %v", requestID, err)
	}
}

// A decision card is the ledger's question, not one an agent is blocked on:
// it never keeps a session busy, awake or on its provider, and a controller
// restart does not fail it.
func TestDecisionCardsDoNotCountAsAgentQuestions(t *testing.T) {
	s, _, conversation := conversationFixture(t)
	ctx := context.Background()
	upsertDecisionCard(t, s, conversation, "dec_1", histClock)
	if pending, err := s.HasPendingConversationInteractions(ctx, conversation); err != nil || pending {
		t.Fatalf("card alone counts as pending=%v err=%v", pending, err)
	}
	upsertAgentQuestion(t, s, conversation, "req-1", histClock.Add(time.Second))
	if pending, err := s.HasPendingConversationInteractions(ctx, conversation); err != nil || !pending {
		t.Fatalf("agent question pending=%v err=%v, want true", pending, err)
	}
	if err := s.FailPendingInputs(ctx, conversation, "", histClock.Add(time.Minute)); err != nil {
		t.Fatalf("FailPendingInputs: %v", err)
	}
	card, ok, err := s.ConversationActivityByRequest(ctx, conversation, domain.DecisionCardRequestID("dec_1"))
	if err != nil || !ok || card.Status != domain.ActivityStatusPending {
		t.Fatalf("card after restart = %+v ok=%v err=%v, want pending", card, ok, err)
	}
	question, ok, err := s.ConversationActivityByRequest(ctx, conversation, "req-1")
	if err != nil || !ok || question.Status != domain.ActivityStatusFailed {
		t.Fatalf("agent question after restart = %+v ok=%v err=%v, want failed", question, ok, err)
	}
}

func TestListPendingDecisionCardsFollowsResolution(t *testing.T) {
	s, _, conversation := conversationFixture(t)
	ctx := context.Background()
	upsertDecisionCard(t, s, conversation, "dec_1", histClock)
	upsertDecisionCard(t, s, conversation, "dec_2", histClock.Add(time.Second))
	upsertAgentQuestion(t, s, conversation, "req-1", histClock.Add(2*time.Second))
	cards, err := s.ListPendingDecisionCards(ctx)
	if err != nil || len(cards) != 2 ||
		cards[0] != (domain.DecisionCardRef{ConversationID: conversation, RequestID: "ao-decision:dec_1"}) ||
		cards[1] != (domain.DecisionCardRef{ConversationID: conversation, RequestID: "ao-decision:dec_2"}) {
		t.Fatalf("pending cards = %+v err=%v", cards, err)
	}
	if err := s.ResolveApproval(ctx, conversation, "ao-decision:dec_1", `{"resolvedBy":"ledger"}`, histClock.Add(time.Minute)); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	cards, err = s.ListPendingDecisionCards(ctx)
	if err != nil || len(cards) != 1 || cards[0].RequestID != "ao-decision:dec_2" {
		t.Fatalf("pending cards after resolve = %+v err=%v", cards, err)
	}
	// Re-projecting an answered card never reopens it.
	upsertDecisionCard(t, s, conversation, "dec_1", histClock.Add(2*time.Minute))
	card, ok, err := s.ConversationActivityByRequest(ctx, conversation, "ao-decision:dec_1")
	if err != nil || !ok || card.Status == domain.ActivityStatusPending {
		t.Fatalf("re-projected answered card = %+v ok=%v err=%v", card, ok, err)
	}
}

// The agent keeps talking while a call waits. The newest page still carries
// the waiting card; the cursor and older pages are unchanged.
func TestNewestConversationPageCarriesOlderWaitingDecisionCards(t *testing.T) {
	s, session, conversation := conversationFixture(t)
	ctx := context.Background()
	upsertDecisionCard(t, s, conversation, "dec_1", histClock)
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("turn-%02d", i)
		if created, err := s.AppendUserMessage(ctx, conversation, session, "gen-1", domain.ConversationMessage{
			ID: id + "-msg", Text: "keep going", Origin: domain.MessageOriginHuman,
		}, id, histClock.Add(time.Duration(i+1)*time.Second)); err != nil || !created {
			t.Fatalf("append %s: created=%v err=%v", id, created, err)
		}
	}
	page, err := s.LoadConversationSnapshotPage(ctx, conversation, 0, 5)
	if err != nil {
		t.Fatalf("newest page: %v", err)
	}
	card := findActivity(page.Activities, "ao-decision:dec_1")
	if card == nil || card.Sequence >= page.OldestSequence || !page.HasMoreBefore {
		t.Fatalf("newest page card=%+v oldest=%d more=%v", card, page.OldestSequence, page.HasMoreBefore)
	}
	// An older page is a plain window: the card is there only if it falls in it.
	older, err := s.LoadConversationSnapshotPage(ctx, conversation, page.OldestSequence, 5)
	if err != nil {
		t.Fatalf("older page: %v", err)
	}
	if findActivity(older.Activities, "ao-decision:dec_1") != nil {
		t.Fatalf("older page that does not reach the card carries it: oldest=%d", older.OldestSequence)
	}
	// A tail read (after a sequence the client holds) is unchanged too.
	tail, err := s.LoadConversationSnapshotRange(ctx, conversation, 0, page.OldestSequence, 5)
	if err != nil {
		t.Fatalf("tail: %v", err)
	}
	if tail.AfterSequence != 0 && findActivity(tail.Activities, "ao-decision:dec_1") != nil {
		t.Fatalf("tail read re-sent the card")
	}
	// Answered: the newest page no longer carries it.
	if err := s.ResolveApproval(ctx, conversation, "ao-decision:dec_1", `{"resolvedBy":"ledger"}`, histClock.Add(time.Hour)); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	page, err = s.LoadConversationSnapshotPage(ctx, conversation, 0, 5)
	if err != nil || findActivity(page.Activities, "ao-decision:dec_1") != nil {
		t.Fatalf("answered card still on newest page: err=%v", err)
	}
}

func findActivity(activities []domain.ConversationActivity, requestID string) *domain.ConversationActivity {
	for i := range activities {
		if activities[i].RequestID == requestID {
			return &activities[i]
		}
	}
	return nil
}
