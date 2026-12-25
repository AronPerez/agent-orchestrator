package decision

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type arrival struct {
	session domain.SessionID
	at      time.Time
}

func (d *operationDelivery) recordArrivals() *[]arrival {
	got := new([]arrival)
	d.deliverer.arrived = func(_ context.Context, id domain.SessionID, at time.Time) {
		*got = append(*got, arrival{id, at})
	}
	return got
}

func wantArrivals(t *testing.T, got *[]arrival, want ...arrival) {
	t.Helper()
	if fmt.Sprint(*got) != fmt.Sprint(want) {
		t.Fatalf("arrivals = %v, want %v", *got, want)
	}
}

func TestDelivererSaysOnceThatAnAnswerOrADismissalArrived(t *testing.T) {
	for name, settle := range map[string]func(*testing.T, *operationDelivery){
		"answer": func(t *testing.T, d *operationDelivery) { answeredCall(t, d.fixture, d.fixture.orch) },
		"dismissal": func(t *testing.T, d *operationDelivery) {
			call := raiseDecision(t, d.fixture, d.fixture.orch)
			if _, err := d.fixture.service.Dismiss(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, ""); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newOperationDelivery(t)
			settle(t, d)
			got := d.recordArrivals()

			d.pass(0, d.fixture.orch, nil, 0)
			sent := d.clock
			d.pass(time.Minute, d.fixture.orch, nil, 0)

			wantArrivals(t, got, arrival{d.fixture.orch, sent})
		})
	}
}

func TestDelivererSaysTheOrchestratorGotAHandedOverAnswer(t *testing.T) {
	d := newOperationDelivery(t)
	answeredCall(t, d.fixture, d.fixture.w1)
	terminateDecisionSession(t, d.fixture, d.fixture.w1)
	got := d.recordArrivals()

	d.pass(0, d.fixture.orch, nil, 0)

	wantArrivals(t, got, arrival{d.fixture.orch, d.clock})
}

func TestDelivererSaysNothingOfAnOverrule(t *testing.T) {
	d := newOperationDelivery(t)
	overruledDecision(t, d.fixture, d.fixture.orch)
	got := d.recordArrivals()

	d.pass(0, d.fixture.orch, nil, 0)

	d.wantSentTo(d.fixture.orch)
	wantArrivals(t, got)
}

func TestDelivererDatesAnArrivalFromWhenTheChatFirstKeptTheAnswer(t *testing.T) {
	d := newChatCopyDelivery(t)
	orch := d.fixture.orch
	call := answeredCall(t, d.fixture, orch)
	d.keepCopyInChat(orch, call, d.running, d.attempted)
	got := d.recordArrivals()
	kept := d.clock

	d.pass(0, orch, ports.ErrDeliveryUnconfirmed, 1)
	wantArrivals(t, got)
	d.pass(time.Minute, orch, nil, 0)

	wantArrivals(t, got, arrival{orch, kept})
}
