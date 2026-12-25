package decision

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/orchestratorevent"
)

// cancelAfterRecord ends the caller's context as soon as a delivery is recorded.
type cancelAfterRecord struct {
	DeliveryStore
	cancel context.CancelFunc
}

func (s cancelAfterRecord) AppendDecisionEntry(ctx context.Context, entry domain.DecisionEntry, at time.Time) (domain.DecisionEntry, domain.DecisionCall, error) {
	saved, call, err := s.DeliveryStore.AppendDecisionEntry(ctx, entry, at)
	if entry.Kind == domain.DecisionKindDelivered {
		s.cancel()
	}
	return saved, call, err
}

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

// A stop or the attempt's deadline can end the context right after the record, and nothing delivers again.
func TestDelivererClosesRemindersWhenTheAttemptEndsRightAfterTheRecord(t *testing.T) {
	d := newOperationDelivery(t)
	answeredCall(t, d.fixture, d.fixture.orch)
	store := d.fixture.store
	reminder, err := store.CreateOrchestratorFollowUp(context.Background(), domain.OrchestratorFollowUp{
		ID: "fu_reply", ProjectID: "shop", Kind: domain.FollowUpTimer, Status: domain.FollowUpOpen,
		TargetKind: domain.FollowUpTargetUser, MatchEvent: domain.FollowUpUserReplied, FireMode: domain.FollowUpUnlessEventBy,
		Instruction: "Approve the green theme?", CreatedBySessionID: d.fixture.orch,
		CreatedAt: d.clock.Add(-time.Minute), DueAt: d.clock.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.deliverer.arrived = orchestratorevent.NewOutcomes(orchestratorevent.OutcomeDeps{
		Store: store, Mode: func(context.Context) domain.OrchestratorMode { return domain.OrchestratorModeV2 },
	}).DecisionArrived
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.deliverer.store = cancelAfterRecord{d.deliverer.store, cancel}

	if _, err := d.deliverer.RunDue(ctx); err != nil {
		t.Fatal(err)
	}

	d.wantSentTo(d.fixture.orch)
	got, _, err := store.GetOrchestratorFollowUp(context.Background(), reminder.ID)
	if err != nil || got.Status != domain.FollowUpSatisfied {
		t.Fatalf("reminder status = %q, err = %v, want satisfied", got.Status, err)
	}
}
