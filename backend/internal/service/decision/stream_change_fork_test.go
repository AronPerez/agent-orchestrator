package decision

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestAMovedQuestionKeepsItsPlaceAndAsksNobodyAgain(t *testing.T) {
	ctx := context.Background()
	f := newDecisionService(t)
	raise := func(session domain.SessionID, title string) string {
		t.Helper()
		input := validRaiseInput()
		input.Title = title
		call, err := f.service.Raise(ctx, Actor{Session: session}, input)
		if err != nil {
			t.Fatal(err)
		}
		return call.ID
	}
	payments, err := f.store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "shop", ParentSessionID: f.orch, Kind: domain.KindWorker, Harness: domain.HarnessFake, DisplayName: "Payments", Mode: domain.SessionModeTUI,
		Activity: domain.Activity{State: domain.ActivityActive, LastActivityAt: *f.now}, CreatedAt: *f.now, UpdatedAt: *f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	move := func(manager domain.SessionID) {
		t.Helper()
		if _, err := f.store.ChangeSessionManager(ctx, domain.ManagerChange{Worker: f.w1, Manager: manager, At: f.now.Add(time.Hour), NoticeID: "n-" + string(manager), LedgerOrigin: "h_a"}); err != nil {
			t.Fatal(err)
		}
	}
	waiting, answered, neighbour := raise(f.w1, "First"), raise(f.w1, "Second"), raise(f.w2, "Third")
	if _, err := f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, answered, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1}); err != nil {
		t.Fatal(err)
	}
	ledger, writer := &fakeNotificationLedger{}, &fakeNotificationWriter{}
	writer.ledger = ledger
	project := func() {
		t.Helper()
		for _, id := range []string{waiting, answered, neighbour} {
			call, _, err := f.store.GetDecisionCall(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			ledger.set(call)
		}
		if err := newTestProjector(ledger, writer).Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	project()
	opened, _, _ := writer.snapshot()
	move(payments.ID)
	project()
	if open, resolved, _ := writer.snapshot(); open != opened || resolved != 0 {
		t.Errorf("notifications = %d open and %d resolved, want %d and 0", open, resolved, opened)
	}
	late := raise(f.w1, "Fourth")
	board, err := f.service.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id     string
		stream domain.SessionID
		name   string
	}{{waiting, payments.ID, "Payments"}, {answered, f.epic, "Checkout epic"}, {neighbour, f.epic, "Checkout epic"}, {late, payments.ID, "Payments"}}
	if len(board.Calls) != len(want) {
		t.Fatalf("board = %+v", board.Calls)
	}
	for i, w := range want {
		if got := board.Calls[i]; got.ID != w.id || got.Raised.StreamSessionID != w.stream || got.Raised.StreamName != w.name {
			t.Errorf("board place %d is %s in %q named %q, want %s in %q named %q", i, got.ID, got.Raised.StreamSessionID, got.Raised.StreamName, w.id, w.stream, w.name)
		}
	}
	found, err := f.service.Search(ctx, Actor{}, "First", 5)
	if err != nil || len(found) != 1 || found[0].Raised.StreamName != "Payments" {
		t.Errorf("search = %+v, %v", found, err)
	}
	if owed, err := f.store.ListDecisionCallsAwaitingDelivery(ctx, "h_a"); err != nil || len(owed) != 1 || owed[0].ID != answered {
		t.Errorf("answers to deliver = %+v, %v", owed, err)
	}
}
