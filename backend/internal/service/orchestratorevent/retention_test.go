package orchestratorevent

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (f *flow) delivered(worker domain.SessionID, note string) domain.ReportRecord {
	f.t.Helper()
	return f.deliveredAs(worker, domain.ReportCheckpoint, note)
}

func (f *flow) deliveredAs(worker domain.SessionID, state domain.ReportState, note string, outputs ...domain.ReportOutput) domain.ReportRecord {
	f.t.Helper()
	rec := f.report(worker, state, note, outputs...)
	if ok, err := f.store.RetireFilteredReport(f.ctx, rec.ID, domain.ReportFilterHold, "test", f.now); err != nil || !ok {
		f.t.Fatalf("retire %s: %v %v", rec.ID, ok, err)
	}
	return f.get(rec.ID)
}

func (f *flow) projects() []domain.ProjectRecord {
	f.t.Helper()
	project, _, err := f.store.GetProject(f.ctx, "proj")
	if err != nil {
		f.t.Fatal(err)
	}
	return []domain.ProjectRecord{project}
}

func (f *flow) exists(id string) bool {
	_, ok, err := f.store.GetReport(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func TestRetentionDeletesOnlyOldDeliveredReports(t *testing.T) {
	f := newFlow(t)
	busy := f.session(domain.KindWorker)
	f.setActivity(busy, domain.ActivityActive)
	worker := f.session(domain.KindWorker)
	old := f.delivered(worker, "old")
	pending := f.report(busy, domain.ReportCheckpoint, "still waiting")
	done := f.report(worker, domain.ReportDone, "done, never delivered")
	f.setPaused(true)
	held := f.report(worker, domain.ReportNeedsInput, "held for the pause")
	f.setPaused(false)
	f.now = f.now.Add(59 * 24 * time.Hour)
	recent := f.delivered(worker, "recent")
	f.now = f.now.Add(2 * 24 * time.Hour)

	exclusive := 0
	r := NewRetention(f.store, func(ctx context.Context, fn func()) error {
		exclusive++
		return f.coordinator.Exclusive(ctx, fn)
	}, nil, nil)
	if err := r.HealthTick(f.ctx, f.projects(), nil, f.now); err != nil {
		t.Fatal(err)
	}
	if f.exists(old.ID) {
		t.Fatal("kept an old delivered report")
	}
	for _, rec := range []domain.ReportRecord{pending, done, held, recent} {
		if !f.exists(rec.ID) {
			t.Fatalf("deleted %s (%s, %s)", rec.ID, rec.State, rec.Note)
		}
	}
	if exclusive == 0 {
		t.Fatal("deleted outside the delivery lock")
	}
	if err := r.HealthTick(f.ctx, f.projects(), nil, f.now.Add(time.Hour)); err != nil || exclusive != 1 {
		t.Fatalf("ran twice in a day: %d, %v", exclusive, err)
	}
}

func TestRetentionBatchesResumesAndSkipsReferencedReports(t *testing.T) {
	f := newFlow(t)
	worker := f.session(domain.KindWorker)
	var ids []string
	for range 7 {
		ids = append(ids, f.delivered(worker, "old").ID)
	}
	watched := ids[0]
	if _, err := f.store.CreateOrchestratorFollowUp(f.ctx, domain.OrchestratorFollowUp{
		ID: "fu_u", ProjectID: "proj", Kind: domain.FollowUpTimer, TargetKind: domain.FollowUpTargetUser, FireMode: domain.FollowUpAtTime,
		DueAt: f.now.Add(100 * 24 * time.Hour), RelatedRef: watched, Instruction: "ask about it", CreatedAt: f.now,
	}); err != nil {
		t.Fatal(err)
	}
	inWake := ids[1]
	f.now = f.now.Add(61 * 24 * time.Hour)

	calls := 0
	interrupted := func(ctx context.Context, fn func()) error {
		calls++
		if calls > 1 {
			return context.Canceled
		}
		fn()
		return nil
	}
	r := NewRetention(f.store, interrupted, func() map[string]bool { return map[string]bool{inWake: true} }, nil)
	r.batch = 2
	if err := r.Run(f.ctx, f.projects(), f.now); err == nil {
		t.Fatal("an interrupted run reported success")
	}
	left := 0
	for _, id := range ids {
		if f.exists(id) {
			left++
		}
	}
	if left != 5 {
		t.Fatalf("after one batch %d reports are left, want 5", left)
	}

	r = NewRetention(f.store, f.coordinator.Exclusive, func() map[string]bool { return map[string]bool{inWake: true} }, nil)
	r.batch = 2
	if err := r.Run(f.ctx, f.projects(), f.now); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		// The open worker's latest report stays too.
		if want := id == watched || id == inWake || id == ids[len(ids)-1]; f.exists(id) != want {
			t.Fatalf("report %s exists = %v, want %v", id, !want, want)
		}
	}
}

func TestRetentionDeletesOldDeliveredDigestItems(t *testing.T) {
	r := newOutcomeRig(t)
	r.queueDigest("old")
	r.userWrites()
	r.queueDigest("still waiting")
	r.now = r.now.Add(61 * 24 * time.Hour)
	if err := NewRetention(r.store, nil, nil, nil).Run(r.ctx, r.projects(), r.now); err != nil {
		t.Fatal(err)
	}
	if texts := r.pendingDigestTexts(); len(texts) != 1 || texts[0] != "still waiting" {
		t.Fatalf("pending digest = %v", texts)
	}
	n, err := r.store.DeleteDeliveredOrchestratorDigestItems(r.ctx, "proj", r.now, 10)
	if err != nil || n != 0 {
		t.Fatalf("delivered items left = %d, %v", n, err)
	}
}

func TestRetentionKeepsTheLatestReportOfAnOpenSession(t *testing.T) {
	f := newFlow(t)
	open, closed := f.session(domain.KindWorker), f.session(domain.KindWorker)
	older := f.delivered(open, "first pass")
	latest := f.delivered(open, "all done")
	gone := f.delivered(closed, "finished long ago")
	f.end(closed)
	f.now = f.now.Add(61 * 24 * time.Hour)
	if err := NewRetention(f.store, f.coordinator.Exclusive, nil, nil).Run(f.ctx, f.projects(), f.now); err != nil {
		t.Fatal(err)
	}
	if !f.exists(latest.ID) {
		t.Fatal("deleted the open session's latest report; its finished turn would look like a silent stop")
	}
	if f.exists(older.ID) || f.exists(gone.ID) {
		t.Fatalf("kept older=%v closed=%v, want both deleted", f.exists(older.ID), f.exists(gone.ID))
	}
}

func TestRetentionKeepsTheLastDoneReportOfEverySession(t *testing.T) {
	f := newFlow(t)
	finished, unfinished, open := f.session(domain.KindWorker), f.session(domain.KindWorker), f.session(domain.KindWorker)
	pr := domain.ReportOutput{Kind: domain.ReportOutputPRCreated, Reference: "https://github.com/example/repo/pull/1"}
	first := f.deliveredAs(finished, domain.ReportDone, "first result")
	result := f.deliveredAs(finished, domain.ReportDone, "final result", pr)
	dropped := f.delivered(unfinished, "gave up")
	standing := f.deliveredAs(open, domain.ReportDone, "done once")
	current := f.delivered(open, "working again")
	f.end(finished)
	f.end(unfinished)
	f.now = f.now.Add(61 * 24 * time.Hour)
	if err := NewRetention(f.store, f.coordinator.Exclusive, nil, nil).Run(f.ctx, f.projects(), f.now); err != nil {
		t.Fatal(err)
	}
	if !f.exists(result.ID) {
		t.Fatal("deleted the finished session's result")
	}
	if got := f.get(result.ID).Outputs; !slices.Equal(got, []domain.ReportOutput{pr}) {
		t.Fatalf("outputs of the result = %v", got)
	}
	if !f.exists(current.ID) || !f.exists(standing.ID) {
		t.Fatalf("open session: latest report kept=%v, last done report kept=%v", f.exists(current.ID), f.exists(standing.ID))
	}
	for _, rec := range []domain.ReportRecord{first, dropped} {
		if f.exists(rec.ID) {
			t.Fatalf("kept an old report: %s", rec.Note)
		}
	}
	if ok, err := f.store.DeleteTerminatedSession(f.ctx, finished); err != nil || !ok {
		t.Fatalf("delete session: %v %v", ok, err)
	}
	if f.exists(result.ID) {
		t.Fatal("the deleted session's result is still there")
	}
}

func TestRetentionKeepsAResultThroughLaterWorkAndTheEnd(t *testing.T) {
	f := newFlow(t)
	worker := f.session(domain.KindWorker)
	result := f.deliveredAs(worker, domain.ReportDone, "finished")
	f.delivered(worker, "one more look")
	f.now = f.now.Add(61 * 24 * time.Hour)
	r := NewRetention(f.store, f.coordinator.Exclusive, nil, nil)
	if err := r.Run(f.ctx, f.projects(), f.now); err != nil {
		t.Fatal(err)
	}
	f.end(worker)
	if err := r.Run(f.ctx, f.projects(), f.now.Add(RetentionInterval)); err != nil {
		t.Fatal(err)
	}
	if !f.exists(result.ID) {
		t.Fatal("the session ended without a new done report and its result is gone")
	}
}

func TestRetentionKeepsAnOvertakenResultMarkedAsOvertaken(t *testing.T) {
	f := newFlow(t)
	overtaken, standing := f.session(domain.KindWorker), f.session(domain.KindWorker)
	result := f.deliveredAs(overtaken, domain.ReportDone, "finished")
	between := f.delivered(overtaken, "started again")
	newest := f.delivered(overtaken, "still at it")
	earlier := f.delivered(standing, "on the way")
	final := f.deliveredAs(standing, domain.ReportDone, "finished")
	f.end(overtaken)
	f.end(standing)
	f.now = f.now.Add(61 * 24 * time.Hour)
	if err := NewRetention(f.store, f.coordinator.Exclusive, nil, nil).Run(f.ctx, f.projects(), f.now); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []domain.ReportRecord{result, newest, final} {
		if !f.exists(rec.ID) {
			t.Fatalf("deleted a kept report: %s", rec.Note)
		}
	}
	for _, rec := range []domain.ReportRecord{between, earlier} {
		if f.exists(rec.ID) {
			t.Fatalf("kept an old report: %s", rec.Note)
		}
	}
	got, err := f.store.ListLatestDoneReportsForSessions(f.ctx, []domain.SessionID{overtaken, standing})
	if err != nil {
		t.Fatal(err)
	}
	if got[overtaken].ID != result.ID || !got[overtaken].Superseded || got[standing].ID != final.ID || got[standing].Superseded {
		t.Fatalf("results = %+v, want only the one with later work superseded", got)
	}
}

func TestRetentionDeletesBehindMoreKeptResultsThanOneBatch(t *testing.T) {
	f := newFlow(t)
	var results, old []string
	for range 5 {
		worker := f.session(domain.KindWorker)
		results = append(results, f.deliveredAs(worker, domain.ReportDone, "finished").ID)
		f.end(worker)
	}
	open := f.session(domain.KindWorker)
	for range 5 {
		old = append(old, f.delivered(open, "old").ID)
	}
	latest := f.delivered(open, "latest")
	f.now = f.now.Add(61 * 24 * time.Hour)

	// The row limit is spent on reports that may go, not on the kept results in front of them.
	ids, err := f.store.ListRetainableReportIDs(f.ctx, "proj", f.now, 2)
	if err != nil || !slices.Equal(ids, old[:2]) {
		t.Fatalf("retainable = %v, %v, want %v", ids, err, old[:2])
	}
	r := NewRetention(f.store, f.coordinator.Exclusive, nil, nil)
	r.batch = 2
	if err := r.Run(f.ctx, f.projects(), f.now); err != nil {
		t.Fatal(err)
	}
	for _, id := range append(results, latest.ID) {
		if !f.exists(id) {
			t.Fatalf("deleted kept report %s", id)
		}
	}
	for _, id := range old {
		if f.exists(id) {
			t.Fatalf("report %s behind the kept results is still there", id)
		}
	}
}

func TestRetentionRunsFromTheHealthLoopInV1(t *testing.T) {
	f := newFlow(t)
	worker := f.session(domain.KindWorker)
	old := f.delivered(worker, "old")
	f.delivered(worker, "latest")
	f.now = f.now.Add(61 * 24 * time.Hour)
	h := f.healthLoop(domain.OrchestratorModeV1)
	h.AddAnyModeTickHook(NewRetention(f.store, f.coordinator.Exclusive, nil, nil))
	if err := h.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	if f.exists(old.ID) {
		t.Fatal("a V1 health pass kept a delivered report older than 60 days")
	}
}
