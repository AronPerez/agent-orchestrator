package store_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

type managerDelivery struct {
	during func()
	errs   []error
	sent   []domain.SessionID
}

func (d *managerDelivery) Submit(_ context.Context, id domain.SessionID, _, _ string) (string, error) {
	d.sent = append(d.sent, id)
	if d.during != nil {
		d.during()
		d.during = nil
	}
	if len(d.errs) == 0 {
		return "turn", nil
	}
	err := d.errs[0]
	d.errs = d.errs[1:]
	return "", err
}

func (*managerDelivery) Interrupt(context.Context, domain.SessionID) error { return nil }

// The manager changes while the report is on its way to the old one.
func TestAManagerChangeInTheMiddleOfADelivery(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		recovery error // of the notice that follows a message that was cut short
		closed   bool  // the old manager closes too
		want     []string
	}{
		"it arrives":                      {want: []string{"before"}},
		"it is refused":                   {err: errors.Errorf("%w: down", reportsvc.ErrNotHandedOver), want: []string{"before", "after"}},
		"the manager is busy":             {err: reportsvc.ErrOrchestratorBusy, want: []string{"before", "after"}},
		"nobody knows":                    {err: errors.New("connection lost"), want: []string{"before", "before"}},
		"it was not observed":             {err: reportsvc.ErrUnacknowledgedDelivery, want: []string{"before", "before"}},
		"it was cut short, then refused":  {err: domain.ErrReportDeliveryTruncated, recovery: errors.Errorf("%w: down", reportsvc.ErrNotHandedOver), want: []string{"before", "before", "before"}},
		"it was cut short, then busy":     {err: domain.ErrReportDeliveryTruncated, recovery: reportsvc.ErrOrchestratorBusy, want: []string{"before", "before", "before"}},
		"nobody knows, and it closed too": {err: errors.New("connection lost"), closed: true, want: []string{"before", "orchestrator"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestStore(t)
			seedProject(t, s, "p")
			orchestrator := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator })
			before, after := managed(t, s, "p", nil), managed(t, s, "p", nil)
			names := map[domain.SessionID]string{orchestrator: "orchestrator", before: "before", after: "after"}
			worker := managed(t, s, "p", startedBy(before))
			fileReport(t, s, worker, before, "r", func(r *domain.ReportRecord) { r.State, r.AvailableAt = domain.ReportNeedsInput, testNow })
			delivery := &managerDelivery{during: func() {
				change(t, s, worker, after)
				if tc.closed {
					rec, _, err := s.GetSession(ctx, before)
					if err != nil {
						t.Fatal(err)
					}
					rec.IsTerminated = true
					if err := s.UpdateSession(ctx, rec); err != nil {
						t.Fatal(err)
					}
				}
			}}
			if tc.err != nil {
				delivery.errs = []error{tc.err}
			}
			if tc.recovery != nil {
				delivery.errs = append(delivery.errs, tc.recovery)
			}
			now := testNow
			c := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: s, Delivery: delivery, Now: func() time.Time { return now }})
			for range 4 {
				_, _ = c.RunDue(ctx)
				now = now.Add(time.Hour)
			}
			var got []string
			for _, id := range delivery.sent {
				got = append(got, names[id])
			}
			if len(got) != len(tc.want) || got[0] != tc.want[0] || got[len(got)-1] != tc.want[len(tc.want)-1] {
				t.Errorf("sent to %v, want %v", got, tc.want)
			}
			if rec, _, err := s.GetReport(ctx, "r"); err != nil || rec.DeliveryState != domain.ReportAcknowledged {
				t.Errorf("report = %+v, %v", rec, err)
			}
		})
	}
}

// A report that waited for days is new to its new manager: one busy moment does not expire it.
func TestAMovedReportDoesNotExpireAtItsFirstTry(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	manager, worker := managed(t, s, "p", nil), managed(t, s, "p", nil)
	fileReport(t, s, worker, "", "r", func(r *domain.ReportRecord) { r.CreatedAt = testNow.AddDate(0, 0, -30) })
	change(t, s, worker, manager)
	delivery := &managerDelivery{errs: []error{reportsvc.ErrOrchestratorBusy}}
	c := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: s, Delivery: delivery, Now: func() time.Time { return testNow }})
	if _, err := c.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, _, err := s.GetReport(ctx, "r"); err != nil || rec.DeliveryState != domain.ReportPending || len(delivery.sent) != 1 {
		t.Fatalf("report = %+v after %v, %v", rec, delivery.sent, err)
	}
}

// unwritable fails its first writes that keep a batch with its recipient.
type unwritable struct {
	*sqlite.Store
	keep, putBack int
}

var errUnwritable = errors.New("disk full")

func (s *unwritable) KeepReportBatchWithRecipient(ctx context.Context, project domain.ProjectID, token string) error {
	if s.keep > 0 {
		s.keep--
		return errUnwritable
	}
	return s.Store.KeepReportBatchWithRecipient(ctx, project, token)
}

func (s *unwritable) ReturnReportBatchToRecipient(ctx context.Context, project domain.ProjectID, token string, at time.Time, lastError string) error {
	if s.putBack > 0 {
		s.putBack--
		return errUnwritable
	}
	return s.Store.ReturnReportBatchToRecipient(ctx, project, token, at, lastError)
}

// A failed write must not leave the reports claimed until a restart, or free them for the new manager.
func TestABatchThatCannotBeKeptIsTriedAgainWithItsRecipient(t *testing.T) {
	for name, failures := range map[string][2]int{"the note fails": {1, 0}, "putting it back fails too": {1, 2}} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestStore(t)
			seedProject(t, s, "p")
			before, after := managed(t, s, "p", nil), managed(t, s, "p", nil)
			worker := managed(t, s, "p", startedBy(before))
			fileReport(t, s, worker, before, "r", func(r *domain.ReportRecord) { r.State, r.AvailableAt = domain.ReportNeedsInput, testNow })
			delivery := &managerDelivery{during: func() { change(t, s, worker, after) }, errs: []error{errors.New("connection lost")}}
			now := testNow
			c := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{
				Store: &unwritable{Store: s, keep: failures[0], putBack: failures[1]}, Delivery: delivery, Now: func() time.Time { return now },
			})
			for range 5 {
				_, _ = c.RunDue(ctx)
				now = now.Add(time.Hour)
			}
			if len(delivery.sent) != 2 || delivery.sent[0] != before || delivery.sent[1] != before {
				t.Errorf("sent to %v, want %s twice", delivery.sent, before)
			}
			if rec, _, err := s.GetReport(ctx, "r"); err != nil || rec.DeliveryState != domain.ReportAcknowledged {
				t.Errorf("report = %+v, %v", rec, err)
			}
		})
	}
}

// A batch put off until later moves now, and what the old manager's tries cost is nothing to the new one.
func TestAReportPutOffArrivesAtTheNewManagerAsNew(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	before, after := managed(t, s, "p", nil), managed(t, s, "p", nil)
	worker := managed(t, s, "p", startedBy(before))
	fileReport(t, s, worker, before, "r", nil)
	if got := claimed(t, s, before, "t"); len(got) != 1 || got[0].DeliveryAttempts != 1 {
		t.Fatalf("claimed = %+v", got)
	}
	change(t, s, worker, after)
	start := time.Now()
	if _, err := s.DeferReportBatch(ctx, "p", "t", start.Add(24*time.Hour), "busy"); err != nil {
		t.Fatal(err)
	}
	rec, _, err := s.GetReport(ctx, "r")
	if err != nil || rec.TargetSessionID != after {
		t.Fatalf("report = %+v, %v", rec, err)
	}
	if rec.MovedAt.Before(start.Add(-time.Second)) || rec.MovedAt.After(time.Now()) {
		t.Errorf("moved at %v, want now", rec.MovedAt)
	}
	if rec.DeliveryAttempts != 0 {
		t.Errorf("%d tries, want none with the new manager", rec.DeliveryAttempts)
	}
}

// Nobody handles moved reports as new arrivals here. They must still be delivered, and not stop delivery for good.
func TestAMovedReportIsDeliveredWithoutARouter(t *testing.T) {
	for name, deliver := range map[string]func(context.Context, *reportsvc.Coordinator) error{
		"when it is due": func(ctx context.Context, c *reportsvc.Coordinator) error {
			_, err := c.RunDue(ctx)
			return err
		},
		"with another wake": func(ctx context.Context, c *reportsvc.Coordinator) error {
			return c.DeliverEvent(ctx, "p", "an event", "event")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := newTestStore(t)
			seedProject(t, s, "p")
			orchestrator := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator })
			manager := managed(t, s, "p", nil)
			worker := managed(t, s, "p", startedBy(manager))
			fileReport(t, s, worker, manager, "r", func(r *domain.ReportRecord) { r.State = domain.ReportNeedsInput })
			s.OnReportsMoved(func() {})
			change(t, s, worker, orchestrator)

			delivery := &managerDelivery{}
			c := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: s, Delivery: delivery, Now: func() time.Time { return testNow }})
			done := make(chan error, 1)
			go func() { done <- deliver(ctx, c) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("delivery never ends")
			}
			if rec, _, err := s.GetReport(ctx, "r"); err != nil || rec.DeliveryState != domain.ReportAcknowledged {
				t.Errorf("report = %+v, %v", rec, err)
			}
			if len(delivery.sent) != 1 || delivery.sent[0] != orchestrator {
				t.Errorf("sent to %v, want %s once", delivery.sent, orchestrator)
			}
		})
	}
}

// movesBeforeClaim runs move once, between the look at the done reports and the claim.
type movesBeforeClaim struct {
	*sqlite.Store
	move func()
}

func (s *movesBeforeClaim) ListPendingReportsOfDoneProjects(ctx context.Context) ([]domain.ReportRecord, error) {
	reports, err := s.Store.ListPendingReportsOfDoneProjects(ctx)
	if s.move != nil {
		s.move()
		s.move = nil
	}
	return reports, err
}

// The claim of a finished worker's report is refused because another worker's report moved just then.
func TestARefusedClaimDoesNotHoldBackADoneReport(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	manager, before, after := managed(t, s, "p", nil), managed(t, s, "p", nil), managed(t, s, "p", nil)
	finished, other := managed(t, s, "p", startedBy(manager)), managed(t, s, "p", startedBy(before))
	fileReport(t, s, finished, manager, "done", func(r *domain.ReportRecord) {
		r.State, r.AvailableAt = domain.ReportDone, testNow.Add(domain.ReportSettlementWindow)
		r.SettlementDeadline = r.AvailableAt
	})
	fileReport(t, s, other, before, "other", nil)
	delivery := &managerDelivery{}
	c := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{
		Store:    &movesBeforeClaim{Store: s, move: func() { change(t, s, other, after) }},
		Delivery: delivery, Now: func() time.Time { return testNow.Add(domain.ReportEarlyFlushDebounce) },
	})
	c.RouteMovedReports(func(context.Context, domain.ReportRecord) {})
	if _, err := c.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(delivery.sent) != 1 || delivery.sent[0] != manager {
		t.Errorf("sent to %v, want the done report with %s now", delivery.sent, manager)
	}
}

// Reports that stay claimed because nothing can be written must leave a trace, but not one for every try.
func TestABatchThatCannotBePutBackIsLogged(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	manager := managed(t, s, "p", nil)
	worker := managed(t, s, "p", startedBy(manager))
	fileReport(t, s, worker, manager, "r", func(r *domain.ReportRecord) { r.State, r.AvailableAt = domain.ReportNeedsInput, testNow })
	store := &unwritable{Store: s, keep: 1, putBack: 1000}
	delivery := &managerDelivery{errs: []error{errors.New("connection lost")}}
	var logs bytes.Buffer
	now := testNow
	c := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{
		Store: store, Delivery: delivery, Now: func() time.Time { return now }, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	lines := func() int { return strings.Count(logs.String(), "\n") }

	_, _ = c.RunDue(ctx)
	if lines() != 0 {
		t.Fatalf("logged before the first new try: %s", logs.String())
	}
	for range 5 {
		now = now.Add(time.Minute)
		_, _ = c.RunDue(ctx)
	}
	if got := logs.String(); lines() != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "report-batch:r") || !strings.Contains(got, errUnwritable.Error()) {
		t.Fatalf("after 5 minutes of failed tries: %q, want one warning that names the batch and the error", got)
	}
	now = now.Add(10 * time.Minute)
	_, _ = c.RunDue(ctx)
	if lines() != 2 {
		t.Fatalf("still failing much later: %q, want a second warning", logs.String())
	}

	store.keep, store.putBack = 1, 0
	delivery.errs = []error{errors.New("connection lost")}
	_, _ = c.RunDue(ctx)
	store.putBack = 1000
	for range 2 {
		now = now.Add(time.Minute)
		_, _ = c.RunDue(ctx)
	}
	if lines() != 3 {
		t.Fatalf("a new failure after the batch was put back: %q, want its own warning", logs.String())
	}

	store.putBack = 0
	for range 2 {
		now = now.Add(time.Hour)
		_, _ = c.RunDue(ctx)
	}
	if rec, _, err := s.GetReport(ctx, "r"); err != nil || rec.DeliveryState != domain.ReportAcknowledged {
		t.Errorf("report = %+v, %v", rec, err)
	}
}
