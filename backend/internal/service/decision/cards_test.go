package decision

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// cardFixture adds a chat-mode session with a conversation to the decision
// service fixture: the asking session a card is shown in.
type cardFixture struct {
	decisionServiceFixture
	chat         domain.SessionID
	conversation string
	cards        *Cards
	projector    *CardProjector
}

func newCardFixture(t *testing.T) cardFixture {
	t.Helper()
	ctx := context.Background()
	fixture := newDecisionService(t)
	base := *fixture.now
	record, err := fixture.store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "shop", Kind: domain.KindWorker, Harness: domain.HarnessFake, DisplayName: "chat-worker",
		Mode:      domain.SessionModeChat,
		Activity:  domain.Activity{State: domain.ActivityActive, LastActivityAt: base},
		Metadata:  domain.SessionMetadata{Branch: "ao/test/chat", WorkspacePath: "/tmp/chat"},
		CreatedAt: base, UpdatedAt: base,
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := fixture.store.CreateConversation(ctx, "conv-chat", domain.ConversationScopeSession, "shop", record.ID, base)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return *fixture.now }
	projector := NewCardProjector(CardProjectorDeps{Store: fixture.store, HostID: "h_a", Now: clock})
	return cardFixture{
		decisionServiceFixture: fixture, chat: record.ID, conversation: conversation.ID, projector: projector,
		cards: NewCards(CardsDeps{Service: fixture.service, Store: fixture.store, Now: clock}),
	}
}

func (f cardFixture) card(t *testing.T, callID string) (domain.ConversationActivity, bool) {
	t.Helper()
	card, ok, err := f.store.ConversationActivityByRequest(context.Background(), f.conversation, domain.DecisionCardRequestID(callID))
	if err != nil {
		t.Fatal(err)
	}
	return card, ok
}

func (f cardFixture) reconcile(t *testing.T) {
	t.Helper()
	if err := f.projector.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

var phone = Actor{Surface: domain.RequestSurfaceMobile}

func TestAnswerOnlyWhileNeedsYouRefusesACallAnsweredElsewhere(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	call := raiseDecision(t, fixture, fixture.w1)
	if _, err := fixture.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1}); err != nil {
		t.Fatal(err)
	}
	// A plain answer may change the standing one; a card's may not.
	_, err := fixture.service.Answer(ctx, phone, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2, OnlyWhileNeedsYou: true, IdempotencyKey: "card-1"})
	if apiCode(err) != "DECISION_WRONG_STATE" {
		t.Fatalf("card answer on an answered call error = %v", err)
	}
	if n := answeredEntries(*fixture.appended, call.ID); n != 1 {
		t.Fatalf("answered entries = %d, want 1", n)
	}
}

func TestCardProjectorShowsLocalCallsInTheAskingChatOnly(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	call, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	// A terminal-mode session has no chat to show a card in.
	tui := raiseDecision(t, f.decisionServiceFixture, f.w1)
	// A call raised on another machine is answered there.
	appendRemoteRaisedCall(t, f.decisionServiceFixture, "dec_remote")
	f.reconcile(t)

	card, ok := f.card(t, call.ID)
	if !ok || card.Kind != domain.ActivityKindUserInput || card.Status != domain.ActivityStatusPending || card.TurnID != "" {
		t.Fatalf("card = %+v ok=%v", card, ok)
	}
	want, err := domain.DecisionCardDetail(call)
	if err != nil {
		t.Fatal(err)
	}
	if string(card.Detail) != string(want) {
		t.Fatalf("card detail = %s\nwant %s", card.Detail, want)
	}
	refs, err := f.store.ListPendingDecisionCards(ctx)
	if err != nil || len(refs) != 1 || refs[0].RequestID != domain.DecisionCardRequestID(call.ID) {
		t.Fatalf("pending cards = %+v err=%v (terminal call %s, remote call must have none)", refs, err, tui.ID)
	}

	// Another pass changes nothing: no duplicate, no rewrite.
	f.reconcile(t)
	again, _ := f.card(t, call.ID)
	if again.ID != card.ID || again.Revision != card.Revision {
		t.Fatalf("second pass rewrote the card: %+v -> %+v", card, again)
	}
}

func TestCardProjectorClosesTheCardWhenTheCallIsAnsweredElsewhere(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	call, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	if _, err := f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1}); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	if card, ok := f.card(t, call.ID); !ok || card.Status == domain.ActivityStatusPending {
		t.Fatalf("card after a desktop answer = %+v ok=%v, want closed", card, ok)
	}
	// It stays closed: the call is no longer waiting.
	f.reconcile(t)
	if card, _ := f.card(t, call.ID); card.Status == domain.ActivityStatusPending {
		t.Fatalf("card reopened: %+v", card)
	}
}

func TestAnsweringACardRecordsTheLedgerAnswerFromThePhone(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	call, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	request := domain.DecisionCardRequestID(call.ID)
	q, c := domain.DecisionCardFields(call.ID)
	content := map[string]any{q: "2", c: "Rotate monthly"}
	if err := f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, content); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	answered, ok, err := f.store.GetDecisionCall(ctx, call.ID)
	if err != nil || !ok {
		t.Fatalf("get call: ok=%v err=%v", ok, err)
	}
	if answered.State != domain.DecisionStateInProgress || answered.Option != 2 || answered.Note != "Rotate monthly" ||
		answered.AnswerSurface != domain.RequestSurfaceMobile || answered.Delivery != domain.DecisionDeliveryPending ||
		answered.AnswerKeyDigest != domain.DecisionIdempotencyKeyDigest(request) {
		t.Fatalf("answered call = %+v", answered)
	}
	if card, _ := f.card(t, call.ID); card.Status == domain.ActivityStatusPending {
		t.Fatalf("card still pending after its answer: %+v", card)
	}
	// The phone retries a send whose response it lost: the same answer, once.
	if err := f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, map[string]any{q: "1"}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := answeredEntries(*f.appended, call.ID); n != 1 {
		t.Fatalf("answered entries after retry = %d, want 1", n)
	}
}

// A card still on a screen after the call was answered elsewhere is stale: it
// never changes the binding answer.
func TestAStaleCardNeverChangesAnAnswerGivenElsewhere(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	call, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	if _, err := f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1}); err != nil {
		t.Fatal(err)
	}
	// The projector has not run yet, so the card is still pending.
	q, _ := domain.DecisionCardFields(call.ID)
	err = f.cards.Resolve(ctx, phone, f.chat, domain.DecisionCardRequestID(call.ID), CardAccept, map[string]any{q: "2"})
	if !errors.Is(err, ports.ErrChatRequestNotPending) {
		t.Fatalf("stale card error = %v, want not pending", err)
	}
	standing, _, _ := f.store.GetDecisionCall(ctx, call.ID)
	if standing.Option != 1 || answeredEntries(*f.appended, call.ID) != 1 {
		t.Fatalf("standing answer changed: %+v", standing)
	}
	if card, _ := f.card(t, call.ID); card.Status == domain.ActivityStatusPending {
		t.Fatalf("stale card left pending: %+v", card)
	}
}

func TestDecliningACardWritesNothingToTheLedger(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	call, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	before := len(*f.appended)
	if err := f.cards.Resolve(ctx, phone, f.chat, domain.DecisionCardRequestID(call.ID), CardDecline, nil); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if len(*f.appended) != before {
		t.Fatalf("decline appended ledger entries: %+v", (*f.appended)[before:])
	}
	if still, _, _ := f.store.GetDecisionCall(ctx, call.ID); still.State != domain.DecisionStateNeedsYou {
		t.Fatalf("call after decline = %+v", still)
	}
	if card, _ := f.card(t, call.ID); card.Status == domain.ActivityStatusPending {
		t.Fatalf("declined card still pending: %+v", card)
	}
	// Declined on the phone stays declined; the desktop still answers the call.
	f.reconcile(t)
	if card, _ := f.card(t, call.ID); card.Status == domain.ActivityStatusPending {
		t.Fatalf("declined card reopened: %+v", card)
	}
}

func TestCardAnswersAreThePersonsAndOnlyThroughTheirOwnSession(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	call, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	request := domain.DecisionCardRequestID(call.ID)
	q, _ := domain.DecisionCardFields(call.ID)
	pick := map[string]any{q: "1"}

	// An agent cannot answer its own call through the card.
	if err := f.cards.Resolve(ctx, Actor{Session: f.chat}, f.chat, request, CardAccept, pick); apiCode(err) != "DECISION_PERSON_ONLY" {
		t.Fatalf("agent answer error = %v", err)
	}
	// The card lives in the asking session; another session's URL finds nothing.
	if err := f.cards.Resolve(ctx, phone, f.w1, request, CardAccept, pick); !errors.Is(err, ports.ErrChatRequestNotPending) {
		t.Fatalf("other session error = %v", err)
	}
	// An answer the card cannot hold is rejected and the card stays answerable.
	if err := f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, map[string]any{q: "Keep"}); apiCode(err) == "" {
		t.Fatalf("non-numeric option error = %v, want a validation error", err)
	}
	if err := f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, map[string]any{q: "9"}); apiCode(err) == "" {
		t.Fatalf("out-of-range option error = %v, want a validation error", err)
	}
	if card, _ := f.card(t, call.ID); card.Status != domain.ActivityStatusPending {
		t.Fatalf("card after refused answers = %+v, want pending", card)
	}
	if n := answeredEntries(*f.appended, call.ID); n != 0 {
		t.Fatalf("answered entries = %d, want 0", n)
	}
}

// The phone keeps one card mounted while the next call's card replaces the
// last, and its form state is not cleared between them. Skip on the second
// card sends that state: it must never become the second call's answer.
func TestConsecutiveCardsNeverCarryAnAnswerOver(t *testing.T) {
	f := newCardFixture(t)
	ctx := context.Background()
	first, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	firstField, _ := domain.DecisionCardFields(first.ID)
	leftover := map[string]any{firstField: "1"}
	if err := f.cards.Resolve(ctx, phone, f.chat, domain.DecisionCardRequestID(first.ID), CardAccept, leftover); err != nil {
		t.Fatalf("answer first card: %v", err)
	}

	// Skip on the second card, with the first card's answer still in the form.
	if err := f.cards.Resolve(ctx, phone, f.chat, domain.DecisionCardRequestID(second.ID), CardAccept, leftover); err != nil {
		t.Fatalf("skip second card: %v", err)
	}
	if n := answeredEntries(*f.appended, second.ID); n != 0 {
		t.Fatalf("skipped card recorded %d answers from the previous card", n)
	}
	if still, _, _ := f.store.GetDecisionCall(ctx, second.ID); still.State != domain.DecisionStateNeedsYou {
		t.Fatalf("second call after skip = %+v, want still waiting", still)
	}
	if card, _ := f.card(t, second.ID); card.Status == domain.ActivityStatusPending {
		t.Fatalf("skipped card still pending: %+v", card)
	}

	// Typing on a third card with the leftovers still there records only what
	// was typed for that card.
	third, err := f.service.Raise(ctx, Actor{Session: f.chat}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	_, thirdCustom := domain.DecisionCardFields(third.ID)
	typed := map[string]any{firstField: "1", thirdCustom: "Use the vault"}
	if err := f.cards.Resolve(ctx, phone, f.chat, domain.DecisionCardRequestID(third.ID), CardAccept, typed); err != nil {
		t.Fatalf("answer third card: %v", err)
	}
	answered, _, _ := f.store.GetDecisionCall(ctx, third.ID)
	if answered.Choice != domain.DecisionChoiceOther || answered.Note != "Use the vault" || answered.Option != 0 {
		t.Fatalf("third call = %+v, want only the typed answer", answered)
	}
}

func TestResultCardAnswersUseStoredRevision(t *testing.T) {
	for _, mode := range []string{"current", "old card", "changed"} {
		t.Run(mode, func(t *testing.T) {
			f := newCardFixture(t)
			ctx := context.Background()
			f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.chat, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
			current := "revision-one"
			f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return current, nil }
			input := validRaiseInput()
			input.ResultReportID, input.Options = "rpt_test", nil
			call, err := f.service.Raise(ctx, Actor{Session: f.chat}, input)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "old card" {
				old := call
				old.Raised.Result = nil
				detail, err := domain.DecisionCardDetail(old)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.store.UpsertActivity(ctx, f.conversation, "", domain.ConversationActivity{ID: "old-card", Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending, RequestID: domain.DecisionCardRequestID(call.ID), Detail: detail}, *f.now); err != nil {
					t.Fatal(err)
				}
			}
			f.reconcile(t)
			if mode == "changed" {
				current = "revision-two"
			}
			q, _ := domain.DecisionCardFields(call.ID)
			request := domain.DecisionCardRequestID(call.ID)
			err = f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, map[string]any{q: "1"})
			if mode == "changed" {
				if apiCode(err) != "DECISION_RESULT_OUTDATED" {
					t.Fatalf("changed error = %v", err)
				}
				if n := answeredEntries(*f.appended, call.ID); n != 0 {
					t.Fatalf("answers = %d", n)
				}
				if card, _ := f.card(t, call.ID); card.Status != domain.ActivityStatusPending {
					t.Fatalf("card = %+v", card)
				}
				if waiting, _, _ := f.store.GetDecisionCall(ctx, call.ID); waiting.State != domain.DecisionStateNeedsYou {
					t.Fatalf("state = %s", waiting.State)
				}
				if err := f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, map[string]any{q: "2"}); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var answer domain.DecisionAnsweredPayload
			for _, entry := range *f.appended {
				if entry.CallID == call.ID && entry.Kind == domain.DecisionKindAnswered {
					if err := json.Unmarshal(entry.Payload, &answer); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := "revision-one"
			if mode == "old card" {
				want = ""
			}
			if answer.SeenResultRevision != want {
				t.Fatalf("seen = %q, want %q", answer.SeenResultRevision, want)
			}
			if err := f.cards.Resolve(ctx, phone, f.chat, request, CardAccept, map[string]any{q: "1"}); err != nil {
				t.Fatal(err)
			}
			if n := answeredEntries(*f.appended, call.ID); n != 1 {
				t.Fatalf("answers after retry = %d", n)
			}
			messenger := newFakeDecisionMessenger()
			deliverer := newTestDeliverer(f.store, messenger, "h_a")
			deliverer.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return current, nil }
			if _, err := deliverer.RunDue(ctx); err != nil {
				t.Fatal(err)
			}
			delivered, _, err := f.store.GetDecisionCall(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantDelivery := domain.DecisionDeliverySent
			if mode == "old card" {
				wantDelivery = domain.DecisionDeliveryOutdated
			}
			if delivered.Delivery != wantDelivery {
				t.Fatalf("delivery = %s, want %s", delivered.Delivery, wantDelivery)
			}
		})
	}
}
