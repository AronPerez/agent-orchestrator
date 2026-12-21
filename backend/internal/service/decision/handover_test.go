package decision

import (
	"context"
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
var handoverKinds = []struct {
	name, opening, title string
	standing             func(*testing.T, decisionServiceFixture) domain.DecisionCall
}{
	{
		"answer", "Decision on a call raised by", "Which auth scheme should the proxy use?",
		func(t *testing.T, f decisionServiceFixture) domain.DecisionCall { return answeredCall(t, f, f.w1) },
	},
	{
		"dismissal", "I dismissed a call raised by", "Which auth scheme should the proxy use?",
		func(t *testing.T, f decisionServiceFixture) domain.DecisionCall {
			call := raiseDecision(t, f, f.w1)
			dismissed, err := f.service.Dismiss(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, "Not enough to go on")
			if err != nil {
				t.Fatal(err)
			}
			return dismissed
		},
	},
	{
		"overrule", "I overruled a decision made for me by", "Closed the duplicate pull request #12",
		func(t *testing.T, f decisionServiceFixture) domain.DecisionCall { return overruledDecision(t, f, f.w1) },
	},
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
			name    string
			deliver func(*operationDelivery, domain.SessionID)
			opening func(opening, name, title string) string
		}{
			{"terminated", func(d *operationDelivery, w1 domain.SessionID) {
				terminateDecisionSession(d.t, d.fixture, w1)
				d.pass(0, w1, nil, 0)
			}, endedOpening},
			{"agent exited", func(d *operationDelivery, w1 domain.SessionID) { d.pass(0, w1, ErrSessionEnded, 0) }, endedOpening},
			{"busy", func(d *operationDelivery, w1 domain.SessionID) {
				d.pass(0, w1, ErrSessionBusy, 1)
				d.pass(operationLimit, w1, ErrSessionBusy, 0)
			}, busyOpening},
		} {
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
