package store_test

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func TestPendingInteractionsFindsAnOrchestratorsQuestion(t *testing.T) {
	ctx := t.Context()
	s, session, conversation := seededChatConversation(t)
	project, err := s.CreateConversation(ctx, "conversation-project", domain.ConversationScopeProject, session.ProjectID, session.ID, testNow)
	if err != nil {
		t.Fatal(err)
	}
	for summary, in := range map[string]domain.ConversationRecord{"Session question?": conversation, "Orchestrator question?": project} {
		if err := s.UpsertActivity(ctx, in.ID, "", domain.ConversationActivity{
			ID: "ask-" + in.ID, Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending,
			Summary: summary, Detail: []byte(`{}`), RequestID: "request-" + in.ID, ProviderItemID: "item-" + in.ID,
		}, testNow); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := s.PendingInteractions(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, item := range pending {
		got[item.Summary] = true
	}
	awaiting, err := s.ListSessionsAwaitingUser(ctx, []domain.SessionID{session.ID, "other"})
	if err != nil || len(awaiting) != 1 || !awaiting[session.ID] {
		t.Fatalf("awaiting = %v, %v, want only the asking session", awaiting, err)
	}
	before := sessionChanges(t, s, session.ID)
	if err := s.ResolveApproval(ctx, project.ID, "request-"+project.ID, `{}`, testNow); err != nil {
		t.Fatal(err)
	}
	if got := sessionChanges(t, s, session.ID); got != before+1 {
		t.Fatalf("the settled question emitted %d session changes, want 1", got-before)
	}
	if awaiting, err = s.ListSessionsAwaitingUser(ctx, []domain.SessionID{session.ID}); err != nil || len(awaiting) != 0 {
		t.Fatalf("awaiting after the answer = %v, %v, want none", awaiting, err)
	}
	if len(pending) != 2 || !got["Session question?"] || !got["Orchestrator question?"] {
		t.Fatalf("pending = %+v, want the session's and its project conversation's questions", pending)
	}
}

func TestPendingApprovalDoesNotOverrideAnotherWait(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	seedProject(t, s, "asks")
	for _, mode := range []domain.SessionMode{domain.SessionModeTUI, domain.SessionModeChat} {
		rec := sampleRecord("asks")
		rec.Mode = mode
		rec.Activity.State = domain.ActivityWaitingInput
		session, err := s.CreateSession(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		conversation, err := s.CreateConversation(ctx, string(mode), domain.ConversationScopeSession, session.ProjectID, session.ID, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertActivity(ctx, conversation.ID, "", domain.ConversationActivity{
			ID: "approval-" + conversation.ID, Kind: domain.ActivityKindApproval, Status: domain.ActivityStatusPending,
			Summary: "Proceed?", RequestID: "request", ProviderItemID: "item",
		}, testNow); err != nil {
			t.Fatal(err)
		}
		got, err := s.ListSessionsAwaitingUser(ctx, []domain.SessionID{session.ID})
		if err != nil || got[session.ID] != (mode == domain.SessionModeChat) {
			t.Fatalf("%s approval = %v, %v", mode, got, err)
		}
		if mode == domain.SessionModeChat {
			if err := s.RecordAccount(ctx, conversation.ID, domain.ConversationAccount{ReauthRequiredAt: &testNow}, testNow); err != nil {
				t.Fatal(err)
			}
			if got, err := s.ListSessionsAwaitingUser(ctx, []domain.SessionID{session.ID}); err != nil || got[session.ID] {
				t.Fatalf("the approval overrides sign-in: %v, %v", got, err)
			}
		}
	}
}

// Only a decision card can be answered without the agent.
func TestAwaitingDecisionFindsOnlyDecisionCards(t *testing.T) {
	ctx := t.Context()
	s, session, conversation := seededChatConversation(t)
	ask := func(kind domain.ActivityKind, requestID string) {
		t.Helper()
		if err := s.UpsertActivity(ctx, conversation.ID, "", domain.ConversationActivity{
			ID: requestID, Kind: kind, Status: domain.ActivityStatusPending, Summary: "?", RequestID: requestID, ProviderItemID: requestID,
		}, testNow); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		ids := []domain.SessionID{session.ID}
		if got, err := s.ListSessionsAwaitingUser(ctx, ids); err != nil || !got[session.ID] {
			t.Errorf("awaiting the user = %v, %v, want it", got, err)
		}
		if got, err := s.ListSessionsAwaitingDecision(ctx, ids); err != nil || got[session.ID] != want {
			t.Errorf("awaiting a decision = %v, %v, want %v", got, err, want)
		}
	}
	ask(domain.ActivityKindUserInput, "question")
	ask(domain.ActivityKindApproval, "approval")
	check(false)
	ask(domain.ActivityKindUserInput, domain.DecisionCardRequestID("dec_1"))
	check(true)
}

func TestRollingBackAnOpenQuestionsTurnIsASessionChange(t *testing.T) {
	ctx := t.Context()
	s, session, conversation := seededChatConversation(t)
	appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "ask me")
	if err := s.BindTurnToProvider(ctx, "turn-a", "provider-turn-a", testNow); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertActivity(ctx, conversation.ID, "provider-turn-a", domain.ConversationActivity{
		ID: "ask", Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending,
		Summary: "Which one?", RequestID: "request", ProviderItemID: "item",
	}, testNow); err != nil {
		t.Fatal(err)
	}
	if awaiting, err := s.ListSessionsAwaitingUser(ctx, []domain.SessionID{session.ID}); err != nil || !awaiting[session.ID] {
		t.Fatalf("awaiting = %v, %v, want the asking session", awaiting, err)
	}
	before := sessionChanges(t, s, session.ID)
	if _, err := s.RollbackTurns(ctx, conversation.ID, "turn-a", testNow); err != nil {
		t.Fatal(err)
	}
	if awaiting, err := s.ListSessionsAwaitingUser(ctx, []domain.SessionID{session.ID}); err != nil || len(awaiting) != 0 {
		t.Fatalf("awaiting after the rollback = %v, %v, want none", awaiting, err)
	}
	if sessionChanges(t, s, session.ID) == before {
		t.Fatal("the rollback emitted no session change")
	}
}

func sessionChanges(t *testing.T, s *sqlite.Store, id domain.SessionID) (n int) {
	t.Helper()
	all, err := s.EventsAfter(t.Context(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range all {
		if event.SessionID == string(id) && !strings.Contains(string(event.Payload), "conversationId") {
			n++
		}
	}
	return n
}
