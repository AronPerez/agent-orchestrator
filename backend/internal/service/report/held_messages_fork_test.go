package report

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// heldDelivery refuses marked submissions, as a chat holding the person's messages does.
type heldDelivery struct {
	held bool
	sent []string
}

func (d *heldDelivery) Submit(ctx context.Context, _ domain.SessionID, message, _ string) (string, error) {
	if d.held && ports.HeldMessagesKeptFromContext(ctx) {
		return "", fmt.Errorf("send orch: %w", ports.ErrMessagesHeld)
	}
	d.sent = append(d.sent, message)
	return "turn-1", nil
}

func (*heldDelivery) Interrupt(context.Context, domain.SessionID) error { return nil }

func heldCoordinator(now *time.Time) (*Coordinator, *coordinatorStore, *heldDelivery) {
	store := newCoordinatorStore(*now)
	store.sessions = []domain.SessionRecord{{ID: "orch", ProjectID: "p", Kind: domain.KindOrchestrator, Mode: domain.SessionModeChat}}
	store.add(reportAt("rep-1", "worker", *now, *now, "tests pass"))
	delivery := &heldDelivery{held: true}
	return NewCoordinator(CoordinatorDeps{
		Store: store, Delivery: delivery, Now: func() time.Time { return *now }, Expiry: time.Hour, MaxDeliveryAttempts: 2,
	}), store, delivery
}

func TestReportsHeldWithThePersonsMessagesNeverExpire(t *testing.T) {
	now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
	c, store, delivery := heldCoordinator(&now)
	for range 3 {
		if delay, err := c.RunDue(context.Background()); err != nil || delay != OrchestratorBusyRetry {
			t.Fatalf("RunDue = %v, %v, want a retry in %v", delay, err, OrchestratorBusyRetry)
		}
		now = now.Add(time.Hour)
	}
	if got := store.reports[0].DeliveryState; got != domain.ReportPending || c.UndeliveredCount("p") != 0 {
		t.Fatalf("report = %s, %d counted as failed", got, c.UndeliveredCount("p"))
	}
	delivery.held = false
	if _, err := c.RunDue(context.Background()); err != nil || len(delivery.sent) != 1 || store.acked != 1 {
		t.Fatalf("after the hold: sent %q, acknowledged %d, %v", delivery.sent, store.acked, err)
	}
}

// An event is not a report: it is delivered as before and takes the reports along.
func TestAnEventWakeIsNotHeldWithThePersonsMessages(t *testing.T) {
	now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
	c, store, delivery := heldCoordinator(&now)
	if err := c.DeliverEvent(context.Background(), "p", "a routine is due", "event-1"); err != nil {
		t.Fatal(err)
	}
	if len(delivery.sent) != 1 || store.acked != 1 {
		t.Fatalf("sent %q, acknowledged %d", delivery.sent, store.acked)
	}
}

// With the event itself gone, only the reports are left, and they wait.
func TestAnEventWakeWithOnlyReportsLeftIsHeld(t *testing.T) {
	now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
	c, store, delivery := heldCoordinator(&now)
	if err := c.DeliverWake(context.Background(), "p", WakeTrigger{Kind: domain.WakeTriggerFollowUp}, "event-1"); err != nil {
		t.Fatal(err)
	}
	if len(delivery.sent) != 0 || store.reports[0].DeliveryState != domain.ReportPending {
		t.Fatalf("sent %q, report %s", delivery.sent, store.reports[0].DeliveryState)
	}
}
