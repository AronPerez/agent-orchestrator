package orchestratorevent

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (f *flow) giveTo(worker, manager domain.SessionID) {
	f.t.Helper()
	if _, err := f.store.ChangeSessionManager(f.ctx, domain.ManagerChange{Worker: worker, Manager: manager, At: f.now, NoticeID: string("n-" + worker + manager)}); err != nil {
		f.t.Fatal(err)
	}
}

// The user follows only the reports of a worker nobody else manages.
func TestAStoredManagerEndsReportsForTheUserOnly(t *testing.T) {
	f := newFlow(t)
	mine := f.userWorker()
	f.wantRidesAlong(f.report(mine, domain.ReportDone, "before"))
	f.giveTo(mine, f.orchestratorID())
	f.report(mine, domain.ReportBlocked, "after")
	f.afterGather()
	if len(f.delivery.sent) != 1 {
		t.Fatalf("%d wakes, want the orchestrator woken by the worker it now manages", len(f.delivery.sent))
	}
}

func TestAReportForAManagerFiresNoWatchOfTheOrchestrator(t *testing.T) {
	f := newFlow(t)
	worker, manager := f.session(domain.KindWorker), f.session(domain.KindWorker)
	watch, err := f.followUps().Create(f.ctx, CreateFollowUpInput{SessionID: f.orchestratorID(), WorkerID: worker, State: "blocked", Instruction: "tell me"})
	if err != nil {
		t.Fatal(err)
	}
	f.giveTo(worker, manager)
	rec := f.report(worker, domain.ReportBlocked, "help")
	if got, _, err := f.store.GetOrchestratorFollowUp(f.ctx, watch.ID); err != nil || got.Status != domain.FollowUpOpen {
		t.Fatalf("watch = %+v, %v", got, err)
	}
	if got := f.get(rec.ID); got.TargetSessionID != manager {
		t.Fatalf("the report goes to %q", got.TargetSessionID)
	}
	if _, err := f.followUps().Create(f.ctx, CreateFollowUpInput{SessionID: f.orchestratorID(), WorkerID: worker, State: "done", Instruction: "tell me"}); !hasCode(err, "FOLLOW_UP_WORKER_REPORTS_TO_PARENT") {
		t.Errorf("a new watch on it: %v", err)
	}
	f.giveTo(worker, "")
	if _, err := f.followUps().Create(f.ctx, CreateFollowUpInput{SessionID: f.orchestratorID(), WorkerID: worker, State: "done", Instruction: "tell me"}); err != nil {
		t.Errorf("back with the orchestrator: %v", err)
	}
}

// A repeat counts on an earlier report only when the same manager gets both.
func TestARepeatForANewManagerIsNotLeftWithTheOldOne(t *testing.T) {
	f := newFlow(t)
	worker, manager := f.session(domain.KindWorker), f.session(domain.KindWorker)
	first := f.report(worker, domain.ReportBlocked, "same words")
	batch, err := f.store.ClaimPendingReportBatch(f.ctx, domain.ReportLane{ProjectID: "proj"}, "t", f.now)
	if err != nil || len(batch) != 1 {
		t.Fatalf("claimed %+v, %v", batch, err)
	}
	if err := f.store.KeepReportBatchWithRecipient(f.ctx, "proj", "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DeferReportBatch(f.ctx, "proj", "t", f.now.Add(time.Hour), "lost"); err != nil {
		t.Fatal(err)
	}
	f.giveTo(worker, manager)
	again := f.report(worker, domain.ReportBlocked, "same words")
	if got := f.get(first.ID); got.TargetSessionID != "" || got.RepeatCount != 1 {
		t.Errorf("first = %+v", got)
	}
	if got := f.get(again.ID); got.TargetSessionID != manager || got.DeliveryState == domain.ReportAcknowledged && len(f.delivery.sent) == 0 {
		t.Errorf("again = %+v", got)
	}
}

// giveAndRoute is giveTo as the daemon runs it: moved reports arrive anew.
func (f *flow) giveAndRoute(worker, manager domain.SessionID) {
	f.t.Helper()
	var ids []string
	f.store.OnReportsMoved(func(moved []string) { ids = append(ids, moved...) })
	f.giveTo(worker, manager)
	reports, err := f.store.MovedReports(f.ctx, ids)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, rec := range reports {
		event, err := domain.EventFromReport(rec)
		if err == nil {
			err = f.filter.Handle(f.ctx, event)
		}
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

// A pause holds what is for the orchestrator, as before; a manager still gets its reports.
func TestAPausedOrchestratorHoldsAReportOnlyWhileItIsItsOwn(t *testing.T) {
	f := newFlow(t)
	h := f.healthLoop(domain.OrchestratorModeV2)
	worker, manager := f.session(domain.KindWorker), f.session(domain.KindWorker)
	f.setPaused(true)
	f.settle(h)
	held := f.report(worker, domain.ReportBlocked, "help")
	if held.FilterReason != domain.ReportHeldPaused {
		t.Fatalf("report under a paused orchestrator = %+v", held)
	}

	f.giveAndRoute(worker, manager)
	if got := f.get(held.ID); got.TargetSessionID != manager || got.FilterReason != "" || got.AvailableAt.After(f.now) {
		t.Fatalf("moved to a manager: %+v, want it due there now", got)
	}
	f.giveAndRoute(worker, "")
	if got := f.get(held.ID); got.TargetSessionID != "" || got.FilterReason != domain.ReportHeldPaused {
		t.Fatalf("back with the paused orchestrator: %+v, want it held again", got)
	}
	f.afterGather()
	if len(f.delivery.sent) != 0 {
		t.Fatalf("%d wakes while paused", len(f.delivery.sent))
	}
	f.setPaused(false)
	f.settle(h)
	f.afterGather()
	if got := f.get(held.ID); got.DeliveryState != domain.ReportAcknowledged || len(f.delivery.sent) != 1 {
		t.Fatalf("after the pause: %d wakes, report %+v", len(f.delivery.sent), got)
	}
}
