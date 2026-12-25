package orchestratorevent

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (r *outcomeRig) nudge(unless domain.FollowUpEvent) string {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	f, err := r.followUps().Create(r.ctx, CreateFollowUpInput{
		SessionID: r.orchestratorID(), User: true, Delay: 2 * time.Hour, Unless: string(unless), Instruction: "Approve the green theme?",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return f.ID
}

func TestDecisionArrivedClosesWhatWaitedForTheUser(t *testing.T) {
	r := newOutcomeRig(t)
	replied, answered, returned := r.nudge(domain.FollowUpUserReplied), r.nudge(domain.FollowUpQuestionAnswered), r.nudge(domain.FollowUpUserReturned)
	arrived := r.now.Add(time.Second)
	r.now = arrived.Add(time.Second)
	later := r.nudge(domain.FollowUpUserReplied)

	// Twice with the same time, as after a delivery that was not confirmed at first.
	for range 2 {
		r.o.DecisionArrived(r.ctx, r.orchestratorID(), arrived)
	}

	for id, want := range map[string]domain.FollowUpStatus{
		replied: domain.FollowUpSatisfied, answered: domain.FollowUpSatisfied,
		returned: domain.FollowUpOpen, later: domain.FollowUpOpen,
	} {
		if got := r.followUp(id); got.Status != want {
			t.Errorf("follow-up waiting for %s = %s, want %s", got.MatchEvent, got.Status, want)
		}
	}
}

func TestDecisionArrivedAtAWorkerClosesNothing(t *testing.T) {
	r := newOutcomeRig(t)
	id := r.nudge(domain.FollowUpUserReplied)

	r.o.DecisionArrived(r.ctx, r.session(domain.KindWorker), r.now.Add(time.Second))

	if got := r.followUp(id); got.Status != domain.FollowUpOpen {
		t.Fatalf("follow-up = %s, want open", got.Status)
	}
}

func TestDecisionArrivedLeavesRemindersAndNotificationsAsTheyAreWhenV2IsSwitchedOff(t *testing.T) {
	r := newOutcomeRig(t)
	r.queueDigest("The docs are ready.")
	id := r.nudge(domain.FollowUpUserReplied)
	r.mode = domain.OrchestratorModeV1

	r.o.DecisionArrived(r.ctx, r.orchestratorID(), r.now.Add(time.Second))

	if got := r.followUp(id); got.Status != domain.FollowUpOpen {
		t.Fatalf("follow-up = %s, want open", got.Status)
	}
	if len(r.alerts) != 0 || len(r.shown) != 0 || len(r.pendingDigestTexts()) != 1 {
		t.Fatalf("alerts %+v chat %+v digest %v, want nothing sent and the digest kept", r.alerts, r.shown, r.pendingDigestTexts())
	}
}
