package orchestratorevent

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/pkg/orchestratorv2"
	needs "github.com/aoagents/agent-orchestrator/backend/pkg/prwatch"
)

func edited[T any](v T) *T { return &v }

func (f *flow) wantFollowUpError(err error, code string) {
	f.t.Helper()
	if !hasCode(err, code) {
		f.t.Fatalf("err = %v, want %s", err, code)
	}
}

func TestTheUserSetsAndSeesFollowUpsInTheApp(t *testing.T) {
	f := newFlow(t)
	svc := f.followUps()
	worker := f.session(domain.KindWorker)
	own, err := svc.Create(f.ctx, CreateFollowUpInput{SessionID: f.orchestratorID(), Delay: time.Hour, Instruction: "check the queue", RequestedBy: domain.FollowUpRequestedByOrchestrator})
	if err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(2 * time.Hour)
	reminder, err := svc.CreateProject(f.ctx, "proj", ProjectFollowUpInput{At: at, Instruction: "call the bank"})
	if err != nil || reminder.RequestedBy != domain.FollowUpRequestedByUser || !reminder.ForUser() || !reminder.DueAt.Equal(at) || reminder.CreatedTurnID != "" {
		t.Fatalf("reminder = %+v, %v; want the user's own, at %v", reminder, err, at)
	}
	watch, err := svc.CreateProject(f.ctx, "proj", ProjectFollowUpInput{WorkerID: worker, Event: "done", Instruction: "tell me"})
	if err != nil || watch.RequestedBy != domain.FollowUpRequestedByUser || watch.MatchState != "done" {
		t.Fatalf("watch = %+v, %v", watch, err)
	}
	for code, in := range map[string]ProjectFollowUpInput{
		"FOLLOW_UP_TIME_PAST":        {At: f.now, Instruction: "x"},
		"FOLLOW_UP_TIME_TOO_FAR":     {At: f.now.Add(MaxFollowUpDelay + time.Minute), Instruction: "x"},
		"FOLLOW_UP_WORKER_NOT_FOUND": {WorkerID: "gone", Event: "done", Instruction: "x"},
	} {
		_, err := svc.CreateProject(f.ctx, "proj", in)
		f.wantFollowUpError(err, code)
	}
	for name, in := range map[string]ProjectFollowUpInput{
		"nothing to wait for":      {Instruction: "x"},
		"two things at once":       {At: at, WorkerID: worker, Event: "done", Instruction: "x"},
		"a state workers must ack": {WorkerID: worker, Event: "checkpoint", Instruction: "x"},
		"no text":                  {At: at},
	} {
		if _, err := svc.CreateProject(f.ctx, "proj", in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ids := func(list []domain.OrchestratorFollowUp, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, fu := range list {
			out = append(out, fu.ID)
		}
		slices.Sort(out)
		return out
	}
	if got, want := ids(svc.ListProjectWithOwn(f.ctx, "proj")), slices.Sorted(slices.Values([]string{own.ID, reminder.ID, watch.ID})); !slices.Equal(got, want) {
		t.Fatalf("all = %v, want %v", got, want)
	}
	if got := ids(svc.ListProject(f.ctx, "proj")); slices.Contains(got, own.ID) {
		t.Fatalf("an older app is shown the orchestrator's own: %v", got)
	}
	f.now = at.Add(time.Minute)
	if err := f.filter.Handle(f.ctx, domain.FollowUpDueEvent(reminder, f.now)); err != nil {
		t.Fatal(err)
	}
	f.runDue()
	if !slices.ContainsFunc(f.delivery.sent, func(s submission) bool {
		return strings.Contains(s.message, "call the bank") && strings.Contains(s.message, "The user set it themselves in the app")
	}) {
		t.Fatalf("wakes = %+v, want the reminder, marked as the user's", f.delivery.sent)
	}
	_, err = svc.EditProject(f.ctx, "proj", reminder.ID, FollowUpEdit{Instruction: edited("too late")})
	f.wantFollowUpError(err, "FOLLOW_UP_NOT_OPEN")
	if err := f.store.UpsertProject(f.ctx, domain.ProjectRecord{ID: "other", Path: t.TempDir(), RegisteredAt: f.now}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.EditProject(f.ctx, "other", own.ID, FollowUpEdit{Instruction: edited("x")})
	f.wantFollowUpError(err, "FOLLOW_UP_NOT_FOUND")
}

// The orchestrator never saw the request, so the wake has to say whose it is.
func TestAWorkerWatchSetInTheAppWakesAsTheUsers(t *testing.T) {
	for name, paused := range map[string]bool{"at once": false, "held while paused": true} {
		t.Run(name, func(t *testing.T) {
			f := newFlow(t)
			h := f.healthLoop(domain.OrchestratorModeV2)
			worker := f.session(domain.KindWorker)
			if _, err := f.followUps().CreateProject(f.ctx, "proj", ProjectFollowUpInput{WorkerID: worker, Event: "done", Instruction: "tell me"}); err != nil {
				t.Fatal(err)
			}
			f.setPaused(paused)
			f.report(worker, domain.ReportDone, "all done")
			f.settle(h)
			f.setPaused(false)
			f.settle(h)
			if len(f.delivery.sent) != 1 || !strings.Contains(f.delivery.sent[0].message, "tell me"+domain.SetInAppNote) || strings.Contains(f.delivery.sent[0].message, "Your watch on") {
				t.Fatalf("wakes = %+v, want one that says the watch is the user's", f.delivery.sent)
			}
		})
	}
}

func TestTheOrchestratorLearnsOfTheUsersChangesWithItsNextWake(t *testing.T) {
	r := newOutcomeRig(t)
	svc := r.followUps()
	svc.SetSerialize(r.coordinator.Exclusive)
	svc.OnUserChanged(r.o.FollowUpChanged)
	set := func(by domain.FollowUpRequester, text string) domain.OrchestratorFollowUp {
		t.Helper()
		fu, err := svc.Create(r.ctx, CreateFollowUpInput{SessionID: r.orchestratorID(), Delay: 5 * time.Hour, Instruction: text, RequestedBy: by})
		if err != nil {
			t.Fatal(err)
		}
		return fu
	}
	moved := set(domain.FollowUpRequestedByOrchestrator, "check the queue")
	gone := set(domain.FollowUpRequestedByOrchestrator, "ping the reviewer")
	users := set(domain.FollowUpRequestedByUser, "stand up")
	at := r.now.Add(8 * time.Hour)
	saved, err := svc.EditProject(r.ctx, "proj", moved.ID, FollowUpEdit{Instruction: edited("check the release"), At: &at})
	if err != nil || saved.RequestedBy != domain.FollowUpRequestedByOrchestrator || saved.Instruction != "check the release" || !saved.DueAt.Equal(at) {
		t.Fatalf("edit = %+v, %v; want the orchestrator's own, changed", saved, err)
	}
	for _, id := range []string{gone.ID, users.ID} {
		if _, err := svc.CancelProject(r.ctx, "proj", id); err != nil {
			t.Fatal(err)
		}
	}
	r.settle(r.h)
	if len(r.delivery.sent) != 0 {
		t.Fatalf("a change woke the orchestrator: %+v", r.delivery.sent)
	}
	wake := func(note string) string {
		t.Helper()
		r.report(r.session(domain.KindWorker), domain.ReportStuck, note)
		r.afterGather()
		message := r.delivery.sent[len(r.delivery.sent)-1].message
		if !strings.Contains(message, note) {
			t.Fatalf("no wake says %q: %s", note, message)
		}
		return message
	}
	first := wake("need a key")
	for _, want := range []string{"The user changed your follow-up " + moved.ID, "check the release", "The user removed your follow-up " + gone.ID, "ping the reviewer"} {
		if !strings.Contains(first, want) {
			t.Errorf("the next wake is missing %q:\n%s", want, first)
		}
	}
	if strings.Contains(first, "stand up") {
		t.Errorf("the wake tells of the user's own removed one:\n%s", first)
	}
	if second := wake("need another key"); strings.Contains(second, "The user changed your follow-up") || strings.Contains(second, "The user removed") {
		t.Errorf("told twice:\n%s", second)
	}
}

func TestAConditionTheUserRewordsIsAskedAgain(t *testing.T) {
	f := newFlow(t)
	svc := f.followUps()
	worker := f.session(domain.KindWorker)
	watch, err := svc.Create(f.ctx, CreateFollowUpInput{SessionID: f.orchestratorID(), WorkerID: worker, State: "checkpoint", Instruction: "the schema is merged", RequestedBy: domain.FollowUpRequestedByOrchestrator})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EditProject(f.ctx, "proj", watch.ID, FollowUpEdit{Instruction: edited("the release is out")}); err != nil {
		t.Fatal(err)
	}
	if last := f.asked[len(f.asked)-1]; len(f.asked) != 2 || !strings.Contains(last.message, "the release is out") || !strings.Contains(last.message, watch.ID) ||
		!strings.Contains(last.message, "replaces") || strings.Contains(f.asked[0].message, "replaces") {
		t.Fatalf("asked = %+v, want the worker asked for the new condition instead of the first", f.asked)
	}
	f.tellErr = domain.ErrInvalidFollowUp
	_, err = svc.EditProject(f.ctx, "proj", watch.ID, FollowUpEdit{Instruction: edited("never heard")})
	f.wantFollowUpError(err, "FOLLOW_UP_WORKER_UNREACHABLE")
	if got := f.followUp(watch.ID).Instruction; got != "the release is out" {
		t.Fatalf("text = %q after the worker could not be asked, want it unchanged", got)
	}
	f.tellErr = nil
	saved, err := svc.EditProject(f.ctx, "proj", watch.ID, FollowUpEdit{Event: edited("done")})
	if err != nil || saved.MatchState != "done" || !saved.DueAt.IsZero() {
		t.Fatalf("edit = %+v, %v; want a done watch without the condition's timeout", saved, err)
	}
	if done := f.report(worker, domain.ReportDone, "all done"); done.FilterDecision != domain.ReportFilterWake || f.followUp(watch.ID).Status != domain.FollowUpFired {
		t.Fatalf("the changed watch did not fire: %+v", f.followUp(watch.ID))
	}
}

func TestAPRWatchTheUserSetsAttachesPRWatch(t *testing.T) {
	r := newPRRig(t)
	r.editConfig(func(c *domain.ProjectConfig) { c.Identity.PRWatch = false })
	r.github.pr = ports.WatchedPR{Read: ports.WatchedPRFound, HeadSHA: "a"}
	in := ProjectFollowUpInput{PR: "https://github.com/acme/web/pull/42", Event: string(domain.PRWatchNewCommits), Instruction: "tell me"}
	watch, err := r.svc.CreateProject(r.ctx, "proj", in)
	if err != nil || watch.RequestedBy != domain.FollowUpRequestedByUser {
		t.Fatalf("watch = %+v, %v", watch, err)
	}
	_, err = r.svc.CreateProject(r.ctx, "proj", in)
	r.wantFollowUpError(err, "PR_ALREADY_WATCHED")
	project, _, err := r.store.GetProject(r.ctx, "proj")
	if err != nil || !project.Config.Identity.PRWatch || project.Config.Identity.Objective != "Fix issues" {
		t.Fatalf("identity = %+v, %v; want PR watch on and the objective kept", project.Config.Identity, err)
	}
	r.github.pr.HeadSHA = "b"
	r.look(time.Minute, 1, "pushed")
	r.lastWakeHas("tell me" + domain.SetInAppNote)
	if last := r.delivery.sent[0].message; strings.Contains(last, orchestratorv2.PRWatchNote) {
		t.Fatalf("the wake tells the orchestrator to keep quiet about what the user asked for:\n%s", last)
	}
}

// Each PR already is what the changed watch waits for, so only what happens after the change may fire it.
func TestAChangedPRWatchCountsFromTheChange(t *testing.T) {
	ready := needs.Facts{Review: needs.ReviewApproved, Merge: needs.MergeMergeable, CommentsUnread: true}
	now := ports.WatchedPR{Read: ports.WatchedPRFound, HeadSHA: "b", ReviewRequestID: "r1", UpdatedAt: "1", CI: ports.WatchedCIFailed, CIRun: "1"}
	for _, tc := range []struct {
		event domain.FollowUpEvent
		at    ports.WatchedPR
		next  func(*ports.WatchedPR)
	}{
		{domain.PRWatchNewCommits, now, func(pr *ports.WatchedPR) { pr.HeadSHA = "c" }},
		{domain.PRWatchReviewRequested, now, func(pr *ports.WatchedPR) { pr.ReviewRequestID = "r2" }},
		{domain.PRWatchAddressed, now, func(pr *ports.WatchedPR) { pr.ReviewRequestID = "r2" }},
		{domain.PRWatchCIFinished, now, func(pr *ports.WatchedPR) { pr.CIRun = "2" }},
		{domain.PRWatchNeedsUser, ports.WatchedPR{Read: ports.WatchedPRFound, HeadSHA: "b", CI: ports.WatchedCIPassed, UpdatedAt: "1", Needs: ready},
			func(pr *ports.WatchedPR) { pr.Needs.Review, pr.Needs.Merge = needs.ReviewRequired, needs.MergeBlocked }},
	} {
		t.Run(string(tc.event), func(t *testing.T) {
			r := newPRRig(t)
			r.github.threads = &ports.WatchedThreads{Read: 1, Total: 1}
			r.github.pr = ports.WatchedPR{Read: ports.WatchedPRFound, HeadSHA: "a", UpdatedAt: "0"}
			watch, err := r.svc.CreateProject(r.ctx, "proj", ProjectFollowUpInput{PR: "acme/web#42", Event: string(domain.OrchestratorPRWatchClosed), Instruction: "tell me"})
			if err != nil {
				t.Fatal(err)
			}
			r.look(6*time.Minute, 0, "first look")
			r.github.pr = tc.at
			r.look(6*time.Minute, 0, "moved on")
			if _, err := r.svc.EditProject(r.ctx, "proj", watch.ID, FollowUpEdit{Event: edited(string(tc.event))}); err != nil {
				t.Fatal(err)
			}
			unseen := r.github.pr
			tc.next(&unseen)
			for range 3 {
				r.look(6*time.Minute, 0, "nothing new since the change")
			}
			r.github.pr = unseen
			r.look(6*time.Minute, 1, "something new")
			if _, err := r.svc.EditProject(r.ctx, "proj", watch.ID, FollowUpEdit{Instruction: edited("keep telling me")}); err != nil {
				t.Fatal(err)
			}
			r.github.pr.Merged = true
			r.look(6*time.Minute, 1, "PR merged")
			_, err = r.svc.EditProject(r.ctx, "proj", watch.ID, FollowUpEdit{Event: edited(string(domain.OrchestratorPRWatchClosed))})
			r.wantFollowUpError(err, "FOLLOW_UP_NOT_OPEN")
		})
	}
}

func TestALookInProgressCannotUndoAnEdit(t *testing.T) {
	r := newPRRig(t)
	r.github.pr = ports.WatchedPR{Read: ports.WatchedPRFound, HeadSHA: "a"}
	before, err := r.svc.CreateProject(r.ctx, "proj", ProjectFollowUpInput{PR: "acme/web#42", Event: string(domain.PRWatchNewCommits), Instruction: "tell me"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.EditProject(r.ctx, "proj", before.ID, FollowUpEdit{Event: edited(string(domain.PRWatchCIFinished))}); err != nil {
		t.Fatal(err)
	}
	want := r.followUp(before.ID)
	if ok, err := r.store.MatchPRWatch(r.ctx, before, "New commits were pushed.", `{"head":"old"}`, r.now); err != nil || ok {
		t.Errorf("matched what it no longer waits for: %v, %v", ok, err)
	}
	if err := r.store.SetPRWatchSeen(r.ctx, before, `{"head":"old"}`); err != nil {
		t.Error(err)
	}
	if err := r.store.SatisfyPRWatch(r.ctx, before, r.now); err != nil {
		t.Error(err)
	}
	if got := r.followUp(before.ID); got != want {
		t.Fatalf("watch = %+v, want it as edited: %+v", got, want)
	}
}

func TestAWatchOrchestratorKeepsOnAWorkersPRStaysRemoved(t *testing.T) {
	r := newPRRig(t)
	r.look(time.Minute, 0, "checks running")
	auto := r.openPRWatches()[0]
	_, err := r.svc.EditProject(r.ctx, "proj", auto.ID, FollowUpEdit{Event: edited(string(domain.PRWatchNewCommits))})
	r.wantFollowUpError(err, "FOLLOW_UP_KEPT_ON_WORKER_PR")
	if _, err := r.svc.CancelProject(r.ctx, "proj", auto.ID); err != nil {
		t.Fatal(err)
	}
	r.observe(domain.CIPassing, domain.ReviewApproved, domain.MergeMergeable)
	r.look(time.Minute, 0, "ready, but the user removed the watch")
	if open := r.openPRWatches(); len(open) != 0 {
		t.Fatalf("the watch came back: %+v", open)
	}
	r.watch(domain.PRWatchNeedsUser, domain.FollowUpRequestedByOrchestrator, "look again")
	if _, err := r.store.CloseOrchestratorFollowUp(r.ctx, r.openPRWatches()[0].ID, domain.FollowUpCanceled, r.now); err != nil {
		t.Fatal(err)
	}
	r.look(time.Minute, 1, "set again, so an older removal no longer counts")
}
