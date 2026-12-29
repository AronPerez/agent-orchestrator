package report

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

// HoldReportBatch defers like the store does, and marks the batch once.
func (s *coordinatorStore) HoldReportBatch(ctx context.Context, project domain.ProjectID, token string, at time.Time, reason string) (int, error) {
	s.mu.Lock()
	for i := range s.reports {
		r := &s.reports[i]
		if r.ProjectID == project && r.DeliveryState == domain.ReportClaimed && r.ClaimToken == token && !strings.Contains(r.DeliveryBatchID, domain.ReportBatchHeldMark) {
			r.DeliveryBatchID += domain.ReportBatchHeldMark
		}
	}
	s.mu.Unlock()
	return s.DeferReportBatch(ctx, project, token, at, reason)
}

// heldDelivery is a chat that can hold the person's messages. With late set, they
// are held only once the coordinator has asked.
type heldDelivery struct {
	held, late  bool
	heldAt      time.Time // when messages waited before, if ever
	sinceErr    error
	sent, keys  []string
	inChat      string // the key of a message the chat has already
	interrupted []domain.SessionID
}

func (d *heldDelivery) MessagesHeld(_ context.Context, _ domain.SessionID, key string) (held, inChat bool, err error) {
	held = d.held && !d.late
	return held, held && key == d.inChat, nil
}

func (d *heldDelivery) MessagesHeldSince(_ context.Context, _ domain.SessionID, since time.Time) (bool, error) {
	return !d.heldAt.IsZero() && !d.heldAt.Before(since), d.sinceErr
}

func (d *heldDelivery) Submit(ctx context.Context, _ domain.SessionID, message, key string) (string, error) {
	if key == d.inChat {
		return "turn-0", nil
	}
	if d.held && ports.HeldMessagesKeptFromContext(ctx) {
		return "", fmt.Errorf("send orch: %w", ports.ErrMessagesHeld)
	}
	d.sent, d.keys = append(d.sent, message), append(d.keys, key)
	return "turn-1", nil
}

func (d *heldDelivery) Interrupt(_ context.Context, id domain.SessionID) error {
	d.interrupted = append(d.interrupted, id)
	return nil
}

// countingComposer counts the wakes composed, which has side effects, and keeps
// the turns it recorded one for.
type countingComposer struct {
	WakeComposer
	composed int
	recorded []string
}

func (c *countingComposer) ComposeWake(_ context.Context, in WakeInput) (Wake, bool) {
	c.composed++
	return Wake{Key: in.DeliveryID, Text: in.Batch.Render(), Input: in}, true
}

func (c *countingComposer) WakeDelivered(_ context.Context, wake Wake, _ domain.SessionID, turnID string) {
	c.recorded = append(c.recorded, wake.Key+" in "+turnID)
}

func heldCoordinator(now *time.Time) (*Coordinator, *coordinatorStore, *heldDelivery) {
	store := newCoordinatorStore(*now)
	store.sessions = []domain.SessionRecord{
		{ID: "orch", ProjectID: "p", Kind: domain.KindOrchestrator, Mode: domain.SessionModeChat},
		{ID: "lead", ProjectID: "p", Kind: domain.KindWorker, Mode: domain.SessionModeChat},
	}
	store.add(reportAt("rep-1", "worker", *now, *now, "tests pass"))
	delivery := &heldDelivery{held: true}
	return NewCoordinator(CoordinatorDeps{
		Store: store, Delivery: delivery, Now: func() time.Time { return *now }, Expiry: time.Hour, MaxDeliveryAttempts: 2,
	}), store, delivery
}

func TestAStuckReportHeldWithThePersonsMessagesNeverInterrupts(t *testing.T) {
	for _, target := range []domain.SessionID{"", "lead"} {
		t.Run("target "+string(target), func(t *testing.T) {
			now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
			c, store, delivery := heldCoordinator(&now)
			composer := &countingComposer{}
			c.SetWakeComposer(composer)
			store.reports = []domain.ReportRecord{childReport("stuck-1", "worker", target, domain.ReportStuck, now, now, "no python3")}
			run := func() {
				t.Helper()
				if _, err := c.RunDue(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				run()
				now = now.Add(time.Hour)
			}
			if len(delivery.interrupted) != 0 || len(store.interrupts) != 0 || composer.composed != 0 || len(delivery.sent) != 0 {
				t.Fatalf("while held: interrupted %v, windows %v, composed %d, sent %q", delivery.interrupted, store.interrupts, composer.composed, delivery.sent)
			}

			// The person acts and their turn runs. A new stuck report comes in before the
			// waiting one is tried again: it is a batch of its own and interrupts.
			run()
			delivery.held = false
			store.add(childReport("stuck-2", "worker-2", target, domain.ReportStuck, now, now, "no network"))
			run()
			want := domain.SessionID("orch")
			if target != "" {
				want = target
			}
			if !slices.Equal(delivery.interrupted, []domain.SessionID{want}) || len(delivery.sent) != 1 || strings.Contains(delivery.sent[0], "no python3") {
				t.Fatalf("new stuck report: interrupted %v, sent %q", delivery.interrupted, delivery.sent)
			}
			if store.reports[0].DeliveryState != domain.ReportPending || store.reports[0].DeliveryBatchID == store.reports[1].DeliveryBatchID {
				t.Fatalf("waiting report = %+v, want it pending in its own batch", store.reports[0])
			}

			now = now.Add(OrchestratorBusyRetry)
			run()
			run()
			if len(delivery.interrupted) != 1 || len(store.interrupts) != 1 {
				t.Fatalf("the report that waited interrupted: %v, windows %v", delivery.interrupted, store.interrupts)
			}
			if len(delivery.sent) != 2 || !strings.Contains(delivery.sent[1], "no python3") || store.acked != 2 || c.UndeliveredCount("p") != 0 {
				t.Fatalf("sent %q, acknowledged %d, failed %d", delivery.sent, store.acked, c.UndeliveredCount("p"))
			}
		})
	}
}

// A repeated stuck report is not tried while its window is open, so it cannot see
// that messages waited in that time. It asks when the window ends.
func TestAStuckReportThatMissedThePersonsHeldMessagesDoesNotInterrupt(t *testing.T) {
	for name, tc := range map[string]struct {
		heldAfter time.Duration // since the report was filed; 0 for never
		err       error
		stops     int
		sent      int
	}{
		"nothing was held":           {stops: 2, sent: 2},
		"held before it was filed":   {heldAfter: -time.Second, stops: 2, sent: 2},
		"held while it waited":       {heldAfter: time.Minute, stops: 1, sent: 2},
		"the chat cannot say so yet": {err: errors.New("database is locked"), stops: 1, sent: 1},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
			c, store, delivery := heldCoordinator(&now)
			delivery.held = false
			store.reports = []domain.ReportRecord{childReport("stuck-1", "worker", "", domain.ReportStuck, now, now, "no python3")}
			run := func() {
				t.Helper()
				if _, err := c.RunDue(context.Background()); !errors.Is(err, delivery.sinceErr) {
					t.Fatal(err)
				}
			}
			run()
			now = now.Add(time.Minute)
			store.add(childReport("stuck-2", "worker", "", domain.ReportStuck, now, now, "no disk space"))
			run()
			if len(delivery.interrupted) != 1 || len(delivery.sent) != 1 {
				t.Fatalf("inside the window: interrupted %v, sent %q", delivery.interrupted, delivery.sent)
			}
			if tc.heldAfter != 0 {
				delivery.heldAt = now.Add(tc.heldAfter)
			}
			delivery.sinceErr = tc.err
			now = now.Add(ReportInterruptWindow)
			run()
			if len(delivery.interrupted) != tc.stops || len(delivery.sent) != tc.sent {
				t.Fatalf("after it: interrupted %v, sent %q", delivery.interrupted, delivery.sent)
			}
		})
	}
}

// The person's messages can come to be held between the check and the send.
func TestReportsHeldWithMessagesOnlyAtTheSendWaitToo(t *testing.T) {
	now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
	c, store, delivery := heldCoordinator(&now)
	delivery.late = true
	if delay, err := c.RunDue(context.Background()); err != nil || delay != OrchestratorBusyRetry {
		t.Fatalf("RunDue = %v, %v", delay, err)
	}
	if got := store.reports[0]; got.DeliveryState != domain.ReportPending || !strings.HasSuffix(got.DeliveryBatchID, domain.ReportBatchHeldMark) {
		t.Fatalf("report = %+v", got)
	}
}

// A report recorded before a crash is sent again under the same key, which the
// chat recognizes, also when it had to wait in between.
func TestReportsHeldWithMessagesKeepTheirDeliveryKey(t *testing.T) {
	now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
	c, _, delivery := heldCoordinator(&now)
	for range 2 {
		if _, err := c.RunDue(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(OrchestratorBusyRetry)
	}
	delivery.held = false
	if _, err := c.RunDue(context.Background()); err != nil || !slices.Equal(delivery.keys, []string{"report-batch:rep-1"}) {
		t.Fatalf("keys = %q, %v", delivery.keys, err)
	}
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

// A stuck report the chat got before a crash is acknowledged, on either path, and
// its wake is recorded, as when any delivery is tried again.
func TestAReportInTheChatIsAcknowledgedWhileMessagesAreHeldWithNoInterrupt(t *testing.T) {
	for name, deliver := range map[string]func(*Coordinator) error{
		"run due": func(c *Coordinator) error { _, err := c.RunDue(context.Background()); return err },
		"wake": func(c *Coordinator) error {
			return c.DeliverWake(context.Background(), "p", WakeTrigger{Kind: domain.WakeTriggerFollowUp}, "event-1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 9, 14, 13, 0, 0, 0, time.UTC)
			c, store, delivery := heldCoordinator(&now)
			store.reports[0].State = domain.ReportStuck
			delivery.inChat = "report-batch:rep-1"
			composer := &countingComposer{}
			c.SetWakeComposer(composer)
			if err := deliver(c); err != nil {
				t.Fatal(err)
			}
			if got := store.reports[0]; got.DeliveryState != domain.ReportAcknowledged || got.DeliveredTurnID != "turn-0" {
				t.Fatalf("report = %s in turn %q", got.DeliveryState, got.DeliveredTurnID)
			}
			if len(delivery.sent) != 0 || len(delivery.interrupted) != 0 || len(store.interrupts) != 0 {
				t.Fatalf("sent %q, interrupted %v, windows %v", delivery.sent, delivery.interrupted, store.interrupts)
			}
			if !slices.Equal(composer.recorded, []string{"report-batch:rep-1 in turn-0"}) {
				t.Fatalf("recorded wakes = %q", composer.recorded)
			}
		})
	}
}

// The notice names the saved batch, which "ao report show" looks up.
func TestRecoveryNoticeOfAReportThatWaitedNamesItsSavedBatch(t *testing.T) {
	batch := PreparedBatch{ID: "report-batch:rep-1" + domain.ReportBatchHeldMark, Reports: []domain.ReportRecord{{ID: "rep-1"}}}
	if notice := batch.RecoveryNotice(); !strings.HasSuffix(notice, "ao report show "+batch.ID) {
		t.Fatalf("notice = %q", notice)
	}
}
