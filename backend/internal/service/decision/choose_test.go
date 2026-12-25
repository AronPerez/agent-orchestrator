package decision

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

var desktop = Actor{Surface: domain.RequestSurfaceDesktop}

func threeChecks(choose string) RaiseInput {
	return RaiseInput{
		Title:   "Which checks should run?",
		Context: "The release is on Friday.",
		Options: []domain.DecisionOption{
			{Label: "Unit", Consequence: "Two minutes.", Recommended: true},
			{Label: "Browser", Consequence: "Ten minutes."},
			{Label: "Load", Consequence: "An hour."},
		},
		Choose: choose,
	}
}

func raiseChecks(t *testing.T, fixture decisionServiceFixture, session domain.SessionID, choose string) domain.DecisionCall {
	t.Helper()
	call, err := fixture.service.Raise(context.Background(), Actor{Session: session}, threeChecks(choose))
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func pickSeveral(options ...int) AnswerInput {
	return AnswerInput{Choice: domain.DecisionChoiceSeveral, Options: options}
}

// answerPayloads returns the stored JSON of a call's answers, without the
// idempotency digest.
func answerPayloads(t *testing.T, fixture decisionServiceFixture, callID string) []string {
	t.Helper()
	entries, err := fixture.store.ListDecisionEntries(context.Background(), callID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		if entry.Kind == domain.DecisionKindAnswered {
			out = append(out, string(entry.Payload))
		}
	}
	return out
}

func TestRaiseStoresSeveralOnlyWhenAsked(t *testing.T) {
	fixture := newDecisionService(t)
	for asked, stored := range map[string]string{"": "", " several ": "several"} {
		if call := raiseChecks(t, fixture, fixture.w1, asked); call.Raised.Choose != stored {
			t.Errorf("asked %q: stored %q, want %q", asked, call.Raised.Choose, stored)
		}
	}
	for _, asked := range []string{"one", "any"} {
		if _, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w1}, threeChecks(asked)); apiCode(err) != "DECISION_INVALID" {
			t.Errorf("asked %q: err = %v", asked, err)
		}
	}
	plan := threeChecks("")
	plan.Reference = domain.PlanFirstDecisionReference
	call, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w2}, plan)
	if err != nil {
		t.Fatal(err)
	}
	if call.TakesSeveral() {
		t.Fatalf("plan approval takes several: %q", call.Raised.Choose)
	}
	plan.Choose = domain.DecisionChooseSeveral
	if _, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w2}, plan); apiCode(err) != "DECISION_INVALID" {
		t.Fatalf("plan approval raised to take several: err = %v", err)
	}
}

func TestAnswerWithSeveralOptionsStoresThemInTheOrderOfTheCall(t *testing.T) {
	fixture := newDecisionService(t)
	call := raiseChecks(t, fixture, fixture.w1, domain.DecisionChooseSeveral)
	input := pickSeveral(3, 1)
	input.IdempotencyKey = "send-1"
	answered, err := fixture.service.Answer(context.Background(), desktop, call.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(answered.ChosenOptions, []int{1, 3}) || answered.ChosenLabel() != "Unit; Load" || answered.Option != 0 {
		t.Fatalf("chosen=%v label=%q option=%d", answered.ChosenOptions, answered.ChosenLabel(), answered.Option)
	}
	// The retry of a lost reply adds no second answer.
	if _, err := fixture.service.Answer(context.Background(), desktop, call.ID, input); err != nil {
		t.Fatal(err)
	}
	if stored := answerPayloads(t, fixture, call.ID); len(stored) != 1 {
		t.Fatalf("answers = %v", stored)
	}
}

func TestOneAnswerCallRefusesSeveralOptions(t *testing.T) {
	fixture := newDecisionService(t)
	ordinary := raiseChecks(t, fixture, fixture.w1, "")
	appendRemoteRaisedCall(t, fixture, "dec_remote")
	for name, callID := range map[string]string{"raised here": ordinary.ID, "raised elsewhere": "dec_remote"} {
		_, err := fixture.service.Answer(context.Background(), desktop, callID, pickSeveral(1, 2))
		if apiCode(err) != "DECISION_INVALID" || !strings.Contains(err.Error(), "This call takes one answer. Pick one option.") {
			t.Errorf("%s: err = %v", name, err)
		}
		if stored := answerPayloads(t, fixture, callID); len(stored) != 0 {
			t.Errorf("%s: recorded %v", name, stored)
		}
		// One option, however it is sent, is still an ordinary answer.
		if _, err := fixture.service.Answer(context.Background(), desktop, callID, pickSeveral(2)); err != nil {
			t.Errorf("%s: one pick: %v", name, err)
		}
		if stored := answerPayloads(t, fixture, callID); !slices.Equal(stored, []string{`{"choice":"option","option":2}`}) {
			t.Errorf("%s: stored %v", name, stored)
		}
	}
}

func TestCallOpenFromBeforeTheMarkAnswersAsBefore(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	payload, err := json.Marshal(domain.DecisionRaisedPayload{
		Title: "Old call", Context: "Raised before the update.", OwnerSessionID: fixture.w1,
		Options: threeChecks("").Options,
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(900_000).UTC()
	if _, _, err := fixture.store.AppendDecisionEntry(ctx, domain.DecisionEntry{
		ID: "dent_old", Origin: "h_a", CallID: "dec_old", Kind: domain.DecisionKindRaised, Payload: payload,
		WrittenAt: at, AuthorKind: domain.DecisionAuthorSession, AuthorSession: fixture.w1,
	}, at); err != nil {
		t.Fatal(err)
	}
	answered, err := fixture.service.Answer(ctx, desktop, "dec_old", AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2})
	if err != nil || answered.ChosenLabel() != "Browser" {
		t.Fatalf("label=%q err=%v", answered.ChosenLabel(), err)
	}
	if stored := answerPayloads(t, fixture, "dec_old"); !slices.Equal(stored, []string{`{"choice":"option","option":2}`}) {
		t.Fatalf("stored %v", stored)
	}
	if _, err := fixture.service.Answer(ctx, desktop, "dec_old", pickSeveral(1, 2)); apiCode(err) != "DECISION_INVALID" {
		t.Fatalf("several on a call from before: err = %v", err)
	}
}

func TestChangingBetweenSeveralAndOneTellsTheSessionTheWholeAnswer(t *testing.T) {
	d := newOperationDelivery(t)
	ctx := context.Background()
	w1 := d.fixture.w1
	call := raiseChecks(t, d.fixture, w1, domain.DecisionChooseSeveral)
	for _, step := range []struct {
		input AnswerInput
		told  string
	}{
		{pickSeveral(1, 3), "\n\nI chose all of these:\n- Unit\n- Load\n\n"},
		{AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2}, "\n\nI chose: Browser\n\n"},
		{pickSeveral(2, 3), "\n\nI chose all of these:\n- Browser\n- Load\n\n"},
	} {
		if _, err := d.fixture.service.Answer(ctx, desktop, call.ID, step.input); err != nil {
			t.Fatal(err)
		}
		d.pass(time.Minute, w1, nil, 0)
		if told := d.messenger.messages[len(d.messenger.messages)-1].text; !strings.Contains(told, step.told) {
			t.Fatalf("told %q, want %q in it", told, step.told)
		}
	}
	if last := d.messenger.messages[2].text; !strings.HasPrefix(last, "Changed decision on your call") || !strings.Contains(last, "This replaces my earlier answer.") {
		t.Fatalf("changed answer told as %q", last)
	}
	want := []string{`{"choice":"several","options":[1,3]}`, `{"choice":"option","option":2}`, `{"choice":"several","options":[2,3]}`}
	if stored := answerPayloads(t, d.fixture, call.ID); !slices.Equal(stored, want) {
		t.Fatalf("stored %v", stored)
	}
}

func TestSearchFindsACallByAnyChosenOption(t *testing.T) {
	fixture := newDecisionService(t)
	call := raiseChecks(t, fixture, fixture.w1, domain.DecisionChooseSeveral)
	if _, err := fixture.service.Answer(context.Background(), desktop, call.ID, pickSeveral(1, 3)); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"Unit", "Load"} {
		found, err := fixture.service.Search(context.Background(), desktop, label, 10)
		if err != nil || len(found) != 1 || found[0].ChosenLabel() != "Unit; Load" {
			t.Fatalf("search %q: %v err=%v", label, callIDs(found), err)
		}
	}
}

func TestPhoneCardRecordsEveryTickedOption(t *testing.T) {
	f := newCardFixture(t)
	call := raiseChecks(t, f.decisionServiceFixture, f.chat, domain.DecisionChooseSeveral)
	f.reconcile(t)
	card, ok := f.card(t, call.ID)
	if !ok || !strings.Contains(string(card.Detail), `"type":"array"`) {
		t.Fatalf("card = %s ok=%v", card.Detail, ok)
	}
	question, _ := domain.DecisionCardFields(call.ID)
	err := f.cards.Resolve(context.Background(), phone, f.chat, domain.DecisionCardRequestID(call.ID), CardAccept,
		map[string]any{question: []any{"3", "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if stored := answerPayloads(t, f.decisionServiceFixture, call.ID); len(stored) != 1 || !strings.Contains(stored[0], `"options":[1,3]`) {
		t.Fatalf("stored %v", stored)
	}
}
