package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const checkLine = "It may still be running. Check it before you start a replacement.\n"

// handoverKinds are the three messages that can go to the orchestrator, each
// with the opening agents recognise it by. standing puts one on a call w-1 raised.
// onlyWhenEnded marks the kind that waits for a busy or stopped owner instead.
var handoverKinds = []struct {
	name, opening, title string
	onlyWhenEnded        bool
	standing             func(*testing.T, decisionServiceFixture) domain.DecisionCall
}{
	{
		"answer", "Decision on a call raised by", "Which auth scheme should the proxy use?", false,
		func(t *testing.T, f decisionServiceFixture) domain.DecisionCall { return answeredCall(t, f, f.w1) },
	},
	{
		"dismissal", "I dismissed a call raised by", "Which auth scheme should the proxy use?", true,
		func(t *testing.T, f decisionServiceFixture) domain.DecisionCall { return dismissedCall(t, f, f.w1) },
	},
	{
		"overrule", "I overruled a decision made for me by", "Closed the duplicate pull request #12", false,
		func(t *testing.T, f decisionServiceFixture) domain.DecisionCall { return overruledDecision(t, f, f.w1) },
	},
}

func dismissedCall(t *testing.T, fixture decisionServiceFixture, session domain.SessionID) domain.DecisionCall {
	t.Helper()
	call := raiseDecision(t, fixture, session)
	dismissed, err := fixture.service.Dismiss(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, "Not enough to go on")
	if err != nil {
		t.Fatal(err)
	}
	return dismissed
}

func endedOpening(opening, name, title string) string {
	return fmt.Sprintf("%s \"%s\", which has ended: \"%s\"\nao://decisions/", opening, name, title)
}

func busyOpening(opening, name, title string) string {
	return fmt.Sprintf("%s \"%s\", which has been busy for 10 minutes: \"%s\"\n%sao://decisions/", opening, name, title, checkLine)
}

// The busy text says "10 minutes" in words the person approved. If the limit
// changes, that text must change with it.
func TestTheBusyTextStatesTheRealOperationLimit(t *testing.T) {
	if operationLimit != 10*time.Minute {
		t.Fatalf("operationLimit = %v, but the hand-over message says 10 minutes", operationLimit)
	}
}

func TestHandoverMessageForABusyOwner(t *testing.T) {
	changed := messageCall()
	changed.Redelivery = true
	dismissed := messageCall()
	dismissed.State, dismissed.StandingKind = domain.DecisionStateDismissed, domain.DecisionKindDismissed
	dismissed.Choice, dismissed.Option, dismissed.Note = "", 0, "Not enough to go on."
	const answerRest = "I chose: OAuth client credentials\n" +
		"Note: Rotate monthly.\n\n" +
		bindingLine + "\n" +
		"Carry this out, or hand it to a worker. When it is done, record what happened in one line:\n" +
		"ao decision outcome dec_1 --for-answer dent_answer --text \"<what happened>\"\n"
	for _, tt := range []struct {
		name string
		call domain.DecisionCall
		want string
	}{
		{"answer", messageCall(), "Decision on a call raised by \"Proxy worker\", which has been busy for 10 minutes: \"Which auth scheme should the proxy use?\"\n" +
			checkLine + "ao://decisions/dec_1\n\n" + answerRest},
		{"changed answer", changed, "Decision on a call raised by \"Proxy worker\", which has been busy for 10 minutes: \"Which auth scheme should the proxy use?\"\n" +
			checkLine + "ao://decisions/dec_1\nThis replaces my earlier answer.\n\n" + answerRest},
		{"dismissal", dismissed, "I dismissed a call raised by \"Proxy worker\", which has been busy for 10 minutes: \"Which auth scheme should the proxy use?\"\n" +
			checkLine + "ao://decisions/dec_1\n\nNote: Not enough to go on.\n\nNothing needs to be carried out.\n"},
		{"overrule", overruledMessageCall(), "I overruled a decision made for me by \"PR worker\", which has been busy for 10 minutes: \"Closed the duplicate pull request #12\"\n" +
			checkLine + "ao://decisions/dec_9\n\nUndo it: Reopen #12; its branch is kept.\nNote: Keep both open.\n\n" + bindingLine + "\n" +
			"Undo it, or hand it to a worker. When it is done, record what happened in one line:\n" +
			"ao decision outcome dec_9 --for-answer dent_overrule --text \"<what happened>\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := DeliveryMessage(tt.call, OwnerBusy); got != tt.want {
				t.Fatalf("DeliveryMessage() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestDelivererTellsTheOrchestratorWhyItGotTheMessage(t *testing.T) {
	for _, kind := range handoverKinds {
		for _, tt := range []struct {
			name           string
			ownerCanReturn bool
			deliver        func(*operationDelivery, domain.SessionID)
			opening        func(opening, name, title string) string
		}{
			{"terminated", false, func(d *operationDelivery, w1 domain.SessionID) {
				terminateDecisionSession(d.t, d.fixture, w1)
				d.pass(0, w1, nil, 0)
			}, endedOpening},
			{"agent exited", true, func(d *operationDelivery, w1 domain.SessionID) { d.pass(0, w1, ErrSessionEnded, 0) }, endedOpening},
			{"busy", true, func(d *operationDelivery, w1 domain.SessionID) {
				d.pass(0, w1, ErrSessionBusy, 1)
				d.pass(operationLimit, w1, ErrSessionBusy, 0)
			}, busyOpening},
		} {
			if kind.onlyWhenEnded && tt.ownerCanReturn {
				continue // TestDelivererHoldsADismissalForTheSessionThatAsked
			}
			t.Run(kind.name+" "+tt.name, func(t *testing.T) {
				d := newOperationDelivery(t)
				kind.standing(t, d.fixture)
				tt.deliver(d, d.fixture.w1)
				d.wantSentTo(d.fixture.orch)
				if got, want := d.messenger.messages[0].text, tt.opening(kind.opening, "w-1", kind.title); !strings.HasPrefix(got, want) {
					t.Fatalf("message =\n%s\nwant it to begin\n%s", got, want)
				}
			})
		}
	}
}

// An owner that ended is no longer busy. When it comes back, only a new full
// limit may hand its answer over as busy.
func TestDelivererForgetsTheBusyWaitOfAnOwnerThatEnded(t *testing.T) {
	d := newOperationDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	answeredCall(t, d.fixture, w1)
	d.pass(0, w1, ErrSessionBusy, 1)

	terminateDecisionSession(t, d.fixture, w1)
	d.messenger.errs[orch] = errors.New("composer busy")
	d.messenger.attempts = nil
	d.pass(time.Minute, w1, nil, 1)
	if !slices.Equal(d.messenger.attempts, []domain.SessionID{orch}) {
		t.Fatalf("attempts while the owner was ended = %v, want the orchestrator at once", d.messenger.attempts)
	}

	record, _, err := d.fixture.store.GetSession(context.Background(), w1)
	if err != nil {
		t.Fatal(err)
	}
	record.IsTerminated = false
	if err := d.fixture.store.UpdateSession(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	d.pass(operationLimit-time.Minute, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, ErrSessionBusy, 1)
	d.wantSentTo()
	d.pass(time.Second, w1, ErrSessionBusy, 0)
	d.wantSentTo(orch)
	if got := d.messenger.messages[0].text; !strings.Contains(got, "which has been busy for 10 minutes") {
		t.Fatalf("message = %s", got)
	}
}

// chatDecisionMessenger keeps a chat's delivery-id rule: a repeated id with the
// same words finds its receipt, and with other words is refused.
type chatDecisionMessenger struct {
	*fakeDecisionMessenger
	tried            []deliveredMessage
	loseConfirmation bool
}

func (m *chatDecisionMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	m.tried = append(m.tried, deliveredMessage{session: id, text: message, entryID: deliveryID})
	if m.errs[id] == nil {
		for _, held := range m.messages {
			if held.session != id || held.entryID != deliveryID {
				continue
			}
			if held.text != message {
				return fmt.Errorf("send %s: %w", id, domain.ErrClientMessageConflict)
			}
			return nil
		}
	}
	if err := m.fakeDecisionMessenger.DeliverAsPerson(ctx, id, message, deliveryID, at); err != nil {
		return err
	}
	if m.loseConfirmation {
		m.loseConfirmation = false
		return fmt.Errorf("confirmation lost after write: %w", ports.ErrDeliveryUnconfirmed)
	}
	return nil
}

func (m *chatDecisionMessenger) triedOn(id domain.SessionID) []deliveredMessage {
	var tried []deliveredMessage
	for _, try := range m.tried {
		if try.session == id {
			tried = append(tried, try)
		}
	}
	return tried
}

func newChatDelivery(t *testing.T) (*operationDelivery, *chatDecisionMessenger) {
	d := newOperationDelivery(t)
	chat := &chatDecisionMessenger{fakeDecisionMessenger: d.messenger}
	d.deliverer.messenger = chat
	return d, chat
}

func TestDelivererSettlesAnUnconfirmedHandoverWhenTheReasonChanges(t *testing.T) {
	for _, kind := range handoverKinds {
		if kind.onlyWhenEnded {
			continue // TestDelivererHoldsADismissalForTheSessionThatAsked
		}
		for _, tt := range []struct {
			name          string
			first, second Handover
			deliver       func(*operationDelivery, domain.SessionID)
		}{
			{"busy then ended", OwnerBusy, OwnerEnded, func(d *operationDelivery, w1 domain.SessionID) {
				d.pass(0, w1, ErrSessionBusy, 1)
				d.pass(operationLimit, w1, ErrSessionBusy, 1)
				d.pass(time.Minute, w1, ErrSessionEnded, 0)
			}},
			{"ended then busy", OwnerEnded, OwnerBusy, func(d *operationDelivery, w1 domain.SessionID) {
				d.pass(0, w1, ErrSessionEnded, 1)
				d.pass(time.Minute, w1, ErrSessionBusy, 1)
				d.pass(operationLimit, w1, ErrSessionBusy, 0)
			}},
		} {
			t.Run(kind.name+" "+tt.name, func(t *testing.T) {
				d, chat := newChatDelivery(t)
				orch := d.fixture.orch
				call := kind.standing(t, d.fixture)
				chat.loseConfirmation = true
				tt.deliver(d, d.fixture.w1)

				first, second := DeliveryMessage(call, tt.first), DeliveryMessage(call, tt.second)
				d.wantSentTo(orch)
				if got := chat.messages[0].text; got != first {
					t.Fatalf("message in the chat =\n%s\nwant\n%s", got, first)
				}
				want := []deliveredMessage{
					{session: orch, text: first, entryID: call.StandingEntryID},
					{session: orch, text: second, entryID: call.StandingEntryID},
					{session: orch, text: first, entryID: call.StandingEntryID},
				}
				if got := chat.triedOn(orch); !slices.Equal(got, want) {
					t.Fatalf("tried on the orchestrator =\n%+v\nwant\n%+v", got, want)
				}
				if stored := getDecisionCall(t, d.fixture, call.ID); stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != orch || !stored.DeliveredFallback {
					t.Fatalf("stored hand-over = %+v", stored)
				}
			})
		}
	}
}

func TestDelivererKeepsAHandoverPendingWhenBothTextsConflict(t *testing.T) {
	d, chat := newChatDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := answeredCall(t, d.fixture, w1)
	chat.messages = []deliveredMessage{{session: orch, text: "Something else", entryID: call.StandingEntryID}}
	d.pass(0, w1, ErrSessionEnded, 1)
	if got := len(chat.triedOn(orch)); got != 2 {
		t.Fatalf("tries in one pass = %d, want 2", got)
	}
	d.wantSentTo(orch)
	if got := strings.Count(d.logs.String(), "\n"); got != 1 {
		t.Fatalf("log lines = %d, want 1:\n%s", got, d.logs.String())
	}
	if got := getDecisionCall(t, d.fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		t.Fatalf("delivery = %q, want pending", got)
	}
}

func TestDelivererTriesOtherWordsOnlyForAConflictingHandover(t *testing.T) {
	t.Run("conflict on the owner's own message", func(t *testing.T) {
		d, chat := newChatDelivery(t)
		answeredCall(t, d.fixture, d.fixture.w1)
		d.pass(0, d.fixture.w1, domain.ErrClientMessageConflict, 1)
		if len(chat.tried) != 1 {
			t.Fatalf("tried = %+v, want the owner once", chat.tried)
		}
	})
	t.Run("another failure of a hand-over", func(t *testing.T) {
		d, chat := newChatDelivery(t)
		answeredCall(t, d.fixture, d.fixture.w1)
		d.messenger.errs[d.fixture.orch] = errors.New("composer busy")
		d.pass(0, d.fixture.w1, ErrSessionEnded, 1)
		if got := len(chat.triedOn(d.fixture.orch)); got != 1 {
			t.Fatalf("tries on the orchestrator = %d, want 1", got)
		}
	})
}

func (d *operationDelivery) wantHeld(call domain.DecisionCall) {
	d.t.Helper()
	d.wantSentTo()
	if slices.Contains(d.messenger.attempts, d.fixture.orch) {
		d.t.Fatalf("attempts = %v, want none on the orchestrator", d.messenger.attempts)
	}
	if got := getDecisionCall(d.t, d.fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		d.t.Fatalf("delivery = %q, want pending", got)
	}
}

func (d *operationDelivery) wantLogLines(want int) {
	d.t.Helper()
	if got := strings.Count(d.logs.String(), "\n"); got != want {
		d.t.Fatalf("log lines = %d, want %d:\n%s", got, want, d.logs.String())
	}
}

func TestDelivererHoldsADismissalForTheSessionThatAsked(t *testing.T) {
	type refusal struct {
		wait time.Duration
		err  error
	}
	for _, tt := range []struct {
		name     string
		refusals []refusal
	}{
		{"agent exited", []refusal{{0, ErrSessionEnded}, {time.Minute, ErrSessionEnded}, {24 * time.Hour, ErrSessionEnded}}},
		{"busy", []refusal{{0, ErrSessionBusy}, {operationLimit, ErrSessionBusy}, {time.Minute, ErrSessionBusy}, {24 * time.Hour, ErrSessionBusy}}},
		{"busy then ended", []refusal{{0, ErrSessionBusy}, {operationLimit, ErrSessionBusy}, {time.Minute, ErrSessionEnded}}},
		{"ended then busy", []refusal{{0, ErrSessionEnded}, {time.Minute, ErrSessionBusy}, {operationLimit, ErrSessionBusy}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newOperationDelivery(t)
			w1 := d.fixture.w1
			call := dismissedCall(t, d.fixture, w1)
			for _, refused := range tt.refusals {
				d.pass(refused.wait, w1, refused.err, 1)
				d.wantHeld(call)
			}
			d.wantLogLines(1)
			if !strings.Contains(d.logs.String(), "call="+call.ID) {
				t.Fatalf("log does not name the call:\n%s", d.logs.String())
			}

			d.pass(time.Minute, w1, nil, 0)
			d.pass(time.Minute, w1, nil, 0)
			d.restart()
			d.pass(time.Minute, w1, nil, 0)
			d.wantSentTo(w1)
			want := "I dismissed your call \"Which auth scheme should the proxy use?\" without choosing.\n" +
				domain.DecisionCallURL(call.ID) + "\n\nNote: Not enough to go on\n\n" +
				"Do not wait for an answer on it. If you still need one, raise a new call that covers what was missing.\n"
			if got := d.messenger.messages[0]; got.text != want || got.entryID != call.StandingEntryID {
				t.Fatalf("message = %+v\nwant\n%s", got, want)
			}
			if stored := getDecisionCall(t, d.fixture, call.ID); stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != w1 || stored.DeliveredFallback {
				t.Fatalf("stored call = %+v", stored)
			}
		})
	}
}

func TestDelivererHoldsADismissalAcrossADaemonRestart(t *testing.T) {
	for _, refused := range []error{ErrSessionBusy, ErrSessionEnded} {
		t.Run(refused.Error(), func(t *testing.T) {
			d := newOperationDelivery(t)
			w1 := d.fixture.w1
			call := dismissedCall(t, d.fixture, w1)
			d.pass(0, w1, refused, 1)
			d.pass(operationLimit, w1, refused, 1)
			d.restart()
			d.pass(time.Minute, w1, refused, 1)
			d.pass(operationLimit, w1, refused, 1)
			d.wantHeld(call)
			d.wantLogLines(2)
			d.pass(time.Minute, w1, nil, 0)
			d.wantSentTo(w1)
		})
	}
}

func TestDelivererHandsAHeldDismissalOverOnceItsSessionEndsForGood(t *testing.T) {
	for _, tt := range []struct {
		name string
		end  func(*testing.T, decisionServiceFixture)
	}{
		{"terminated", func(t *testing.T, f decisionServiceFixture) { terminateDecisionSession(t, f, f.w1) }},
		{"deleted", func(t *testing.T, f decisionServiceFixture) {
			terminateDecisionSession(t, f, f.w1)
			if deleted, err := f.store.DeleteTerminatedSession(context.Background(), f.w1); err != nil || !deleted {
				t.Fatalf("DeleteTerminatedSession() = %v, %v", deleted, err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newOperationDelivery(t)
			w1, orch := d.fixture.w1, d.fixture.orch
			call := dismissedCall(t, d.fixture, w1)
			d.pass(0, w1, ErrSessionBusy, 1)
			d.pass(operationLimit, w1, ErrSessionEnded, 1)
			d.wantHeld(call)

			tt.end(t, d.fixture)
			d.pass(time.Minute, w1, nil, 0)
			d.pass(time.Minute, w1, nil, 0)
			d.wantSentTo(orch)
			want := "I dismissed a call raised by \"w-1\", which has ended: \"Which auth scheme should the proxy use?\"\n" +
				domain.DecisionCallURL(call.ID) + "\n\nNote: Not enough to go on\n\nNothing needs to be carried out.\n"
			if got := d.messenger.messages[0].text; got != want {
				t.Fatalf("message =\n%s\nwant\n%s", got, want)
			}
			if stored := getDecisionCall(t, d.fixture, call.ID); stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != orch || !stored.DeliveredFallback {
				t.Fatalf("stored hand-over = %+v", stored)
			}
			if len(d.deliverer.waits) != 0 {
				t.Fatalf("still remembers %v", d.deliverer.waits)
			}
		})
	}
}

// An answer recorded while the dismissal waits is the only thing sent, and it
// waits its own full limit for a busy owner.
func TestDelivererDropsAHeldDismissalForANewerAnswer(t *testing.T) {
	for _, tt := range []struct {
		name    string
		refused error
		deliver func(*operationDelivery) domain.SessionID
		opening string
	}{
		{"owner back", ErrSessionEnded, func(d *operationDelivery) domain.SessionID {
			d.pass(time.Minute, d.fixture.w1, nil, 0)
			return d.fixture.w1
		}, "Decision on your call"},
		{"owner still busy", ErrSessionBusy, func(d *operationDelivery) domain.SessionID {
			d.pass(time.Minute, d.fixture.w1, ErrSessionBusy, 1)
			d.pass(operationLimit-time.Second, d.fixture.w1, ErrSessionBusy, 1)
			d.wantSentTo()
			d.pass(time.Second, d.fixture.w1, ErrSessionBusy, 0)
			return d.fixture.orch
		}, "Decision on a call raised by"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newOperationDelivery(t)
			w1 := d.fixture.w1
			dismissed := dismissedCall(t, d.fixture, w1)
			d.pass(0, w1, tt.refused, 1)
			d.pass(operationLimit, w1, tt.refused, 1)
			d.wantHeld(dismissed)
			answered, err := d.fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, dismissed.ID, AnswerInput{
				Choice: domain.DecisionChoiceOption, Option: 1,
			})
			if err != nil {
				t.Fatal(err)
			}

			recipient := tt.deliver(d)
			d.pass(time.Minute, w1, nil, 0)
			d.wantSentTo(recipient)
			if got := d.messenger.messages[0]; got.entryID != answered.StandingEntryID || !strings.HasPrefix(got.text, tt.opening) {
				t.Fatalf("message = %+v, want the answer %s", got, answered.StandingEntryID)
			}
			entries, err := d.fixture.store.ListDecisionEntries(context.Background(), dismissed.ID)
			if err != nil {
				t.Fatal(err)
			}
			statuses := make(map[string]string)
			for _, entry := range entries {
				var payload domain.DecisionDeliveredPayload
				if entry.Kind == domain.DecisionKindDelivered && json.Unmarshal(entry.Payload, &payload) == nil {
					statuses[payload.ForEntry] = payload.Status
				}
			}
			if len(statuses) != 2 || statuses[dismissed.StandingEntryID] != domain.DecisionDeliveredSuperseded || statuses[answered.StandingEntryID] != domain.DecisionDeliveredSent {
				t.Fatalf("delivery statuses = %v", statuses)
			}
		})
	}
}

// Versions before dismissals waited could leave the busy text unconfirmed in
// the orchestrator's chat. Once the owner has ended, that message settles it.
func TestDelivererSettlesADismissalAnOlderVersionHandedOverAsBusy(t *testing.T) {
	d, chat := newChatDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := dismissedCall(t, d.fixture, w1)
	chat.messages = []deliveredMessage{{session: orch, text: DeliveryMessage(call, OwnerBusy), entryID: call.StandingEntryID}}
	terminateDecisionSession(t, d.fixture, w1)
	d.pass(0, w1, nil, 0)
	d.wantSentTo(orch)
	if stored := getDecisionCall(t, d.fixture, call.ID); stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != orch || !stored.DeliveredFallback {
		t.Fatalf("stored hand-over = %+v", stored)
	}
}

func confirmCarriedOut(t *testing.T, fixture decisionServiceFixture, call domain.DecisionCall) domain.DecisionCall {
	t.Helper()
	confirmed, err := fixture.service.CarriedOut(context.Background(), Actor{Session: fixture.w1}, call.ID)
	if err != nil {
		t.Fatal(err)
	}
	return confirmed
}

func TestDelivererSettlesAHandedOverOverruleConfirmedCarriedOutSince(t *testing.T) {
	for _, tt := range []struct {
		name         string
		first, retry error
		sent         Handover
	}{
		{"ended, then ended", ErrSessionEnded, ErrSessionEnded, OwnerEnded},
		{"ended, then busy", ErrSessionEnded, ErrSessionBusy, OwnerEnded},
		{"busy, then busy", ErrSessionBusy, ErrSessionBusy, OwnerBusy},
		{"busy, then ended", ErrSessionBusy, ErrSessionEnded, OwnerBusy},
	} {
		for _, lost := range []string{"confirmation", "record"} {
			t.Run(tt.name+", lost "+lost, func(t *testing.T) {
				d, chat := newChatDelivery(t)
				w1, orch := d.fixture.w1, d.fixture.orch
				call := overruledDecision(t, d.fixture, w1)
				if lost == "confirmation" {
					chat.loseConfirmation = true
				} else {
					d.deliverer.store = &failingAppendStore{DeliveryStore: d.fixture.store, fail: true}
				}
				pastLimit := false
				handOver := func(ownerErr error, wantPending int) {
					t.Helper()
					if errors.Is(ownerErr, ErrSessionBusy) && !pastLimit {
						d.pass(0, w1, ownerErr, 1)
						d.pass(operationLimit, w1, ownerErr, wantPending)
					} else {
						d.pass(time.Minute, w1, ownerErr, wantPending)
					}
					pastLimit = errors.Is(ownerErr, ErrSessionBusy)
				}
				handOver(tt.first, 1)
				d.wantSentTo(orch)

				confirmed := confirmCarriedOut(t, d.fixture, call)
				if DeliveryMessage(confirmed, tt.sent) == DeliveryMessage(call, tt.sent) {
					t.Fatal("confirming carried out did not change the words")
				}
				handOver(tt.retry, 0)

				d.wantSentTo(orch)
				for _, try := range chat.triedOn(orch) {
					if try.entryID != call.StandingEntryID {
						t.Fatalf("tried under %s, want %s", try.entryID, call.StandingEntryID)
					}
				}
				stored := getDecisionCall(t, d.fixture, call.ID)
				if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != orch || !stored.DeliveredFallback || !stored.Decided.CarriedOut {
					t.Fatalf("stored hand-over = %+v", stored)
				}
				entries, err := d.fixture.store.ListDecisionEntries(context.Background(), call.ID)
				if err != nil {
					t.Fatal(err)
				}
				var kinds []domain.DecisionEntryKind
				for _, entry := range entries {
					kinds = append(kinds, entry.Kind)
				}
				want := []domain.DecisionEntryKind{domain.DecisionKindDecided, domain.DecisionKindOverruled, domain.DecisionKindCarriedOut, domain.DecisionKindDelivered}
				if !slices.Equal(kinds, want) {
					t.Fatalf("history = %v, want %v", kinds, want)
				}
			})
		}
	}
}

func TestDelivererTriesOnlyTheFourOverruleTexts(t *testing.T) {
	d, chat := newChatDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := overruledDecision(t, d.fixture, w1)
	confirmed := confirmCarriedOut(t, d.fixture, call)
	chat.messages = []deliveredMessage{{session: orch, text: "Something else", entryID: call.StandingEntryID}}
	d.pass(0, w1, ErrSessionEnded, 1)

	var tried []string
	for _, try := range chat.triedOn(orch) {
		tried = append(tried, try.text)
	}
	want := []string{
		DeliveryMessage(confirmed, OwnerEnded), DeliveryMessage(confirmed, OwnerBusy),
		DeliveryMessage(call, OwnerEnded), DeliveryMessage(call, OwnerBusy),
	}
	if !slices.Equal(tried, want) {
		t.Fatalf("tried =\n%q\nwant\n%q", tried, want)
	}
	d.wantSentTo(orch)
	if got := getDecisionCall(t, d.fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		t.Fatalf("delivery = %q, want pending", got)
	}
	if got := strings.Count(d.logs.String(), "\n"); got != 1 {
		t.Fatalf("log lines = %d, want 1:\n%s", got, d.logs.String())
	}
}
