package orchestratorevent

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

func (f *flow) waitOn(worker, on domain.SessionID, note string) domain.ReportRecord {
	f.t.Helper()
	return f.v2report(reportsvc.CreateInput{SessionID: worker, State: domain.ReportWaiting, Note: note, WaitingOnSessionID: on})
}

func (f *flow) wantWait(worker domain.SessionID, want *domain.SessionWaitingOn) {
	f.t.Helper()
	sessions := sessionsvc.NewWithDeps(sessionsvc.Deps{Store: f.store, DataDir: f.t.TempDir()})
	one, err := sessions.Get(f.ctx, worker)
	if err != nil {
		f.t.Fatal(err)
	}
	list, err := sessions.List(f.ctx, sessionsvc.ListFilter{ProjectID: "proj"})
	if err != nil {
		f.t.Fatal(err)
	}
	got := map[string]*domain.SessionWaitingOn{"get": one.WaitingOn}
	for _, sess := range list {
		if sess.ID == worker {
			got["list"] = sess.WaitingOn
		} else if sess.WaitingOn != nil {
			f.t.Fatalf("session %s waits on %+v", sess.ID, sess.WaitingOn)
		}
	}
	if len(got) != 2 {
		f.t.Fatalf("session %s is not in the list", worker)
	}
	for from, wait := range got {
		if (wait == nil) != (want == nil) || (wait != nil && *wait != *want) {
			f.t.Fatalf("%s: wait = %+v, want %+v", from, wait, want)
		}
	}
}

func (f *flow) end(id domain.SessionID) {
	f.t.Helper()
	rec, _, err := f.store.GetSession(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	rec.IsTerminated = true
	if err := f.store.UpdateSession(f.ctx, rec); err != nil {
		f.t.Fatal(err)
	}
}

func TestChangedAwaitedSessionIsANewReport(t *testing.T) {
	f := newFlow(t)
	worker, first, second := f.session(domain.KindWorker), f.session(domain.KindWorker), f.session(domain.KindWorker)
	one := f.waitOn(worker, first, "needs the result")
	repeat := f.waitOn(worker, first, "needs the result")
	if got := f.get(one.ID); got.RepeatCount != 2 || repeat.FilterReason != "repeat of "+one.ID {
		t.Fatalf("same session and note = x%d, %q; want them merged", got.RepeatCount, repeat.FilterReason)
	}
	f.wantWait(worker, &domain.SessionWaitingOn{SessionID: first, ReportID: one.ID, Note: "needs the result", Since: one.CreatedAt})

	two := f.waitOn(worker, second, "needs the result")
	if two.DeliveryState != domain.ReportPending || f.get(one.ID).RepeatCount != 2 {
		t.Fatalf("another session with the same note = %+v; want a report of its own", two)
	}
	f.wantWait(worker, &domain.SessionWaitingOn{SessionID: second, ReportID: two.ID, Note: "needs the result", Since: two.CreatedAt})
}

func TestWaitOnASessionCancelsASameNoteCooldownWake(t *testing.T) {
	f := newFlow(t)
	worker, other := f.session(domain.KindWorker), f.session(domain.KindWorker)
	first := f.deliveredStuck(worker, "needs the result")
	f.now = f.now.Add(3 * time.Minute)
	f.report(worker, domain.ReportStuck, "needs the result")
	f.waitOn(worker, other, "needs the result")
	f.now = first.AcknowledgedAt.Add(StuckCooldown + time.Minute)
	f.runDue()
	if len(f.delivery.sent) != 1 {
		t.Fatalf("a held stuck woke after the worker went on to wait: %+v", f.delivery.sent)
	}
}

func TestWaitLastsUntilItsOwnWorkerReportsOrEnds(t *testing.T) {
	for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFlow(t)
			f.mode = mode
			worker, other := f.session(domain.KindWorker), f.session(domain.KindWorker)
			f.wantWait(worker, nil)
			rec := f.waitOn(worker, other, "needs the result")
			want := &domain.SessionWaitingOn{SessionID: other, ReportID: rec.ID, Note: "needs the result", Since: rec.CreatedAt}
			f.wantWait(worker, want)

			if _, err := f.reports.CreateImmediateOnce(f.ctx, reportsvc.CreateInput{SessionID: worker, Message: "past its timebox"}, "k"); err != nil {
				t.Fatal(err)
			}
			f.wantWait(worker, want)
			f.end(other)
			f.wantWait(worker, want)

			f.v2report(reportsvc.CreateInput{SessionID: worker, State: domain.ReportDone, Note: "finished"})
			f.wantWait(worker, nil)
		})
	}

	f := newFlow(t)
	worker, other := f.session(domain.KindWorker), f.session(domain.KindWorker)
	f.waitOn(worker, other, "needs the result")
	f.end(worker)
	f.wantWait(worker, nil)
}

func TestSilentReportDoesNotEndAWait(t *testing.T) {
	f := newFlow(t)
	worker, other := f.session(domain.KindWorker), f.session(domain.KindWorker)
	rec := f.v2report(reportsvc.CreateInput{SessionID: worker, State: domain.ReportWaiting, Note: "needs the result", WaitingFor: time.Minute, WaitingOnSessionID: other})
	h := f.healthLoop(domain.OrchestratorModeV2)
	f.turn(worker, f.now, f.now.Add(time.Second))
	f.now = f.now.Add(30 * time.Minute)
	f.tick(h)
	if len(f.silentReports(worker)) == 0 {
		t.Fatal("no silent report was written")
	}
	f.wantWait(worker, &domain.SessionWaitingOn{SessionID: other, ReportID: rec.ID, Note: "needs the result", Since: rec.CreatedAt})
}
