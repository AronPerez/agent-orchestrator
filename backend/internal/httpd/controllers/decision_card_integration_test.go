package controllers_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// End to end through the real ledger, card projector, store and route: a chat
// session raises a call, its chat gets the card, and the phone's answer (the
// install id on the request) becomes the call's binding ledger answer,
// recorded as from the phone. The card closes, and a retry records nothing.
func TestPhoneAnswersADecisionThroughItsChatCard(t *testing.T) {
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	base := time.Now().UTC().Truncate(time.Second)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), DisplayName: "Shop", RegisteredAt: base}); err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "shop", Kind: domain.KindWorker, Harness: domain.HarnessFake, DisplayName: "worker",
		Mode:      domain.SessionModeChat,
		Activity:  domain.Activity{State: domain.ActivityActive, LastActivityAt: base},
		Metadata:  domain.SessionMetadata{Branch: "ao/test/worker", WorkspacePath: "/tmp/worker"},
		CreatedAt: base, UpdatedAt: base,
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "conv-1", domain.ConversationScopeSession, "shop", session.ID, base)
	if err != nil {
		t.Fatal(err)
	}
	ledger := decisionsvc.New(decisionsvc.Deps{Store: store, HostID: "h_here"})
	call, err := ledger.Raise(ctx, decisionsvc.Actor{Session: session.ID}, decisionsvc.RaiseInput{
		Title: "Keep or revert the merge?", Context: "Two held PRs merged.",
		Options: []domain.DecisionOption{
			{Label: "Keep", Consequence: "Leave both merged.", Recommended: true},
			{Label: "Revert", Consequence: "Open revert PRs."},
		},
	})
	if err != nil {
		t.Fatalf("raise: %v", err)
	}
	if err := decisionsvc.NewCardProjector(decisionsvc.CardProjectorDeps{Store: store, HostID: "h_here"}).Reconcile(ctx); err != nil {
		t.Fatalf("project cards: %v", err)
	}
	request := domain.DecisionCardRequestID(call.ID)
	card, ok, err := store.ConversationActivityByRequest(ctx, conversation.ID, request)
	if err != nil || !ok || card.Status != domain.ActivityStatusPending {
		t.Fatalf("card = %+v ok=%v err=%v", card, ok, err)
	}

	server := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{
		Sessions: newFakeSessionService(), Conversations: &fakeConversationService{},
		DecisionCards: decisionsvc.NewCards(decisionsvc.CardsDeps{Service: ledger, Store: store}),
	}, httpd.ControlDeps{}))
	t.Cleanup(server.Close)
	optionField, _ := domain.DecisionCardFields(call.ID)
	answer := func() int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost,
			server.URL+"/api/v1/sessions/"+string(session.ID)+"/conversation/inputs/ao-decision%3A"+call.ID+"/resolve",
			bytes.NewReader([]byte(`{"action":"accept","content":{"`+optionField+`":"2"}}`)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(httpd.InstallIDHeader, "phone-install-1")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if status := answer(); status != http.StatusNoContent {
		t.Fatalf("phone answer status = %d", status)
	}
	answered, _, err := store.GetDecisionCall(ctx, call.ID)
	if err != nil {
		t.Fatal(err)
	}
	if answered.State != domain.DecisionStateInProgress || answered.Option != 2 || answered.ChosenLabel() != "Revert" ||
		answered.AnswerSurface != domain.RequestSurfaceMobile || answered.Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("answered call = %+v", answered)
	}
	if card, _, _ := store.ConversationActivityByRequest(ctx, conversation.ID, request); card.Status == domain.ActivityStatusPending {
		t.Fatalf("card still pending: %+v", card)
	}
	// A lost response is retried: success again, and still one answer.
	if status := answer(); status != http.StatusNoContent {
		t.Fatalf("retry status = %d", status)
	}
	entries, err := store.ListDecisionEntries(ctx, call.ID)
	if err != nil {
		t.Fatal(err)
	}
	answers := 0
	for _, entry := range entries {
		if entry.Kind == domain.DecisionKindAnswered {
			answers++
		}
	}
	if answers != 1 {
		t.Fatalf("answered entries = %d, want 1", answers)
	}
}
