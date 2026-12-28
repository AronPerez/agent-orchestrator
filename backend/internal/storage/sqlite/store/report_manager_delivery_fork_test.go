package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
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
		err    error
		closed bool // the old manager closes too
		want   []string
	}{
		"it arrives":                      {want: []string{"before"}},
		"it is refused":                   {err: errors.Errorf("%w: down", reportsvc.ErrNotHandedOver), want: []string{"before", "after"}},
		"the manager is busy":             {err: reportsvc.ErrOrchestratorBusy, want: []string{"before", "after"}},
		"nobody knows":                    {err: errors.New("connection lost"), want: []string{"before", "before"}},
		"it was not observed":             {err: reportsvc.ErrUnacknowledgedDelivery, want: []string{"before", "before"}},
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
