package orchestratorevent

import (
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A reminder that used its attempts goes to the digest after a pause, as in any other wake.
func TestUnpauseLeavesAUsedUpReminderToTheDigest(t *testing.T) {
	for name, withOthers := range map[string]bool{"held alone": false, "held with other follow-ups": true} {
		t.Run(name, func(t *testing.T) {
			r := newOutcomeRig(t)
			set := func(in CreateFollowUpInput) domain.OrchestratorFollowUp {
				t.Helper()
				in.SessionID = r.orchestratorID()
				f, err := r.followUps().Create(r.ctx, in)
				if err != nil {
					t.Fatal(err)
				}
				return f
			}
			reminder := func(attempts int, instruction string) domain.OrchestratorFollowUp {
				t.Helper()
				return set(CreateFollowUpInput{
					User: true, Delay: 2 * time.Hour, Unless: string(domain.FollowUpQuestionAnswered),
					MaxAttempts: attempts, Instruction: instruction,
				})
			}
			usedUp := reminder(1, "pick a database")
			var listed []domain.OrchestratorFollowUp
			if withOthers {
				listed = []domain.OrchestratorFollowUp{
					reminder(3, "pick a region"),
					set(CreateFollowUpInput{User: true, Delay: 4 * time.Hour, Instruction: "share the release summary"}),
					set(CreateFollowUpInput{Delay: 4 * time.Hour, Instruction: "check CI"}),
				}
			}
			r.now = r.now.Add(2*time.Hour + domain.WakeGatherWindow)
			r.tick(r.h)
			if got := r.followUp(usedUp.ID); len(r.delivery.sent) != 1 || got.Status != domain.FollowUpOpen || got.Attempts != 1 {
				t.Fatalf("last nudge: submissions = %+v, reminder = %+v", r.delivery.sent, got)
			}

			r.setPaused(true)
			r.tick(r.h)
			r.now = r.now.Add(3 * time.Hour)
			r.tick(r.h)
			r.setPaused(false)
			r.settle(r.h)
			r.settle(r.h) // later passes send nothing again

			var after strings.Builder
			for _, sent := range r.delivery.sent[1:] {
				after.WriteString(sent.message)
			}
			// The wake also names every open follow-up in its status; only these two say one is due.
			for _, due := range []string{"follow-up " + usedUp.ID + " came due", "Follow-up " + usedUp.ID + " with the user is due"} {
				if strings.Contains(after.String(), due) {
					t.Fatalf("the used-up reminder was listed as due:\n%s", after.String())
				}
			}
			// One attempt for the nudge, one counted when it is closed for the digest.
			if got := r.followUp(usedUp.ID); got.Status != domain.FollowUpTimedOut || got.Attempts != 2 {
				t.Fatalf("used-up reminder = %+v", got)
			}
			if texts := r.pendingDigestTexts(); len(texts) != 1 || texts[0] != "Still waiting on you: pick a database" {
				t.Fatalf("digest = %v", texts)
			}
			if want := min(len(listed), 1); len(r.delivery.sent)-1 != want {
				t.Fatalf("wakes after the pause = %d, want %d:\n%s", len(r.delivery.sent)-1, want, after.String())

			}
			for _, f := range listed {
				if !strings.Contains(after.String(), "follow-up "+f.ID+" came due") {
					t.Fatalf("wake lacks %q:\n%s", f.Instruction, after.String())
				}
			}
		})
	}
}
