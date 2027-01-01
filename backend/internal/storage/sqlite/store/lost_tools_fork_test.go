package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// openToolRows stores, outside any turn, a row of every sort an agent can leave.
func openToolRows(t *testing.T, s *sqlite.Store, conversation string) {
	t.Helper()
	for id, row := range map[string]domain.ConversationActivity{
		"command":       {Kind: domain.ActivityKindCommand},
		"file change":   {Kind: domain.ActivityKindFileChange},
		"tool":          {Kind: domain.ActivityKindMCPTool},
		"tool, thought": {Kind: domain.ActivityKindReasoning, Detail: []byte(`{"providerToolName":"Task"}`)},
		"child's step":  {Kind: domain.ActivityKindCommand, Detail: []byte(`{"parentProviderItemId":"launch"}`)},
		"thought":       {Kind: domain.ActivityKindReasoning},
		"app action":    {Kind: domain.ActivityKindAOAction},
		"ended command": {Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusCompleted},
	} {
		row.ID, row.ProviderItemID, row.Summary = conversation+id, id, id
		if row.Status == "" {
			row.Status = domain.ActivityStatusRunning
		}
		if err := s.UpsertActivity(context.Background(), conversation, "", row, histClock); err != nil {
			t.Fatalf("store %s: %v", id, err)
		}
	}
}

func expectToolRows(t *testing.T, s *sqlite.Store, conversation, when string, tools, thought domain.ActivityStatus) {
	t.Helper()
	for id, want := range map[string]domain.ActivityStatus{
		"command": tools, "file change": tools, "tool": tools, "tool, thought": tools, "child's step": tools,
		"thought": thought, "app action": domain.ActivityStatusRunning, "ended command": domain.ActivityStatusCompleted,
	} {
		got, found, err := s.ActivityStatusByProviderItem(context.Background(), conversation, id)
		if err != nil || !found {
			t.Fatalf("read %s: found=%v err=%v", id, found, err)
		}
		if got != want {
			t.Errorf("%s, %s = %q, want %q", when, id, got, want)
		}
	}
}

func TestToolsOfALostAgentFail(t *testing.T) {
	const running, failed = domain.ActivityStatusRunning, domain.ActivityStatusFailed
	ctx, later := context.Background(), histClock.Add(time.Minute)

	t.Run("at once", func(t *testing.T) {
		s, session, conversation := conversationFixture(t)
		openToolRows(t, s, conversation)
		if owned, err := s.CleanupOwnedControllerWork(ctx, session, conversation, "older", true, later); err != nil || owned {
			t.Fatalf("clean-up of a replaced controller: owned=%v err=%v", owned, err)
		}
		expectToolRows(t, s, conversation, "after a replaced controller", running, running)
		if owned, err := s.CleanupOwnedControllerWork(ctx, session, conversation, "gen-1", true, later); err != nil || !owned {
			t.Fatalf("clean-up: owned=%v err=%v", owned, err)
		}
		expectToolRows(t, s, conversation, "after the agent's own controller", failed, running)
	})

	t.Run("at the next start", func(t *testing.T) {
		s, session, conversation := conversationFixture(t)
		openToolRows(t, s, conversation)
		now := time.Now().UTC().Truncate(time.Second)
		if err := s.UpsertReview(ctx, domain.Review{
			ID: "review", SessionID: session, ProjectID: "hist", Harness: domain.ReviewerCodex, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		reviewer, err := s.CreateReviewConversation(ctx, "reviewer", "review", "hist", session, now)
		if err != nil {
			t.Fatal(err)
		}
		if claimed, err := s.ClaimReviewChatController(ctx, "review", "provider", "review-gen", now); err != nil || !claimed {
			t.Fatalf("claim: %v, %v", claimed, err)
		}
		openToolRows(t, s, reviewer.ID)

		if err := s.FinishLostTurnlessWork(ctx, conversation, later); err != nil {
			t.Fatal(err)
		}
		expectToolRows(t, s, conversation, "after the start", failed, failed)
		expectToolRows(t, s, reviewer.ID, "the worker's start, its reviewer", running, running)

		if owned, err := s.CleanupOwnedReviewControllerWork(ctx, "review", reviewer.ID, "review-gen", later); err != nil || !owned {
			t.Fatalf("reviewer's clean-up: owned=%v err=%v", owned, err)
		}
		expectToolRows(t, s, reviewer.ID, "after the reviewer's clean-up", failed, running)
	})
}

func TestLostCommandAllowedAfterItsTurn(t *testing.T) {
	ctx := t.Context()
	s, session, conversation := conversationFixture(t)
	seedToolTurn(t, s, conversation, session, "first", 1, histClock)
	later := histClock.Add(time.Minute)
	mustNoError(t, s.UpsertActivity(ctx, conversation, "", domain.ConversationActivity{
		ID: "approval", Kind: domain.ActivityKindApproval, Status: domain.ActivityStatusResolved,
		Detail: []byte(`{"toolItemId":"first-exec-0","decision":"yes","decisions":[{"id":"yes","kind":"allow_once"}]}`),
	}, later))
	command := domain.ConversationActivity{ProviderItemID: "first-exec-0", Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning}
	mustNoError(t, s.UpsertActivity(ctx, conversation, "", command, later.Add(time.Second)))
	before := activitiesByID(t, s, conversation)["first-tool-0"]
	now := later.Add(time.Minute)
	owned, err := s.CleanupOwnedControllerWork(ctx, session, conversation, "gen-1", true, now)
	if err != nil || !owned {
		t.Fatalf("cleanup: owned=%v err=%v", owned, err)
	}
	got := activitiesByID(t, s, conversation)[before.ID]
	if got.Status != domain.ActivityStatusFailed || got.TurnID != "first" || got.Revision != before.Revision+1 || !got.UpdatedAt.Equal(now) {
		t.Fatalf("command after agent loss = %+v", got)
	}
	seedToolTurn(t, s, conversation, session, "second", 0, now.Add(time.Minute))
	mustNoError(t, s.UpsertActivity(ctx, conversation, "provider-second", command, now.Add(2*time.Minute)))
	mustNoError(t, s.FinishLostTurnlessWork(ctx, conversation, now.Add(3*time.Minute)))
	if got := activitiesByID(t, s, conversation)[before.ID]; got.Status != domain.ActivityStatusRunning {
		t.Fatalf("old approval matched a reused id: %+v", got)
	}
}
