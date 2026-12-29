package orchestratorevent

import (
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// stopQueued cancels the message that just carried the reports, as a person's
// Stop does while it waits in the queue.
func (f *flow) stopQueued() {
	f.t.Helper()
	last := len(f.delivery.sent)
	if last != 1 {
		f.t.Fatalf("submissions = %+v, want one", f.delivery.sent)
	}
	id := f.orchestratorID()
	record, _, err := f.store.GetSession(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	record.Metadata.ControllerGeneration = "generation-1"
	if err := f.store.UpdateSession(f.ctx, record); err != nil {
		f.t.Fatal(err)
	}
	conversation, err := f.store.CreateConversation(f.ctx, "chat", domain.ConversationScopeSession, "proj", id, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.AppendUserMessage(f.ctx, conversation.ID, id, "generation-1", domain.ConversationMessage{
		ID: "wake", Origin: domain.MessageOriginAutomation, Text: f.delivery.sent[0].message, ClientMessageID: f.delivery.sent[0].key,
	}, "turn-1", f.now); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.CancelQueuedTurns(f.ctx, conversation.ID, f.now, f.now, "", domain.QueueStoppedByPerson); err != nil {
		f.t.Fatal(err)
	}
	f.delivery.sent, f.delivery.cleared = nil, last
}

// However long nobody writes, a stopped report wakes nobody and is not given up.
func TestAStoppedReportNeitherWakesNorExpires(t *testing.T) {
	for _, state := range []domain.ReportState{domain.ReportDone, domain.ReportStuck, domain.ReportNeedsInput, domain.ReportCheckpoint} {
		f := newFlow(t)
		worker := f.session(domain.KindWorker)
		rec := f.report(worker, state, "the news")
		if state == domain.ReportCheckpoint {
			if err := f.coordinator.DeliverEvent(f.ctx, "proj", "a routine is due", "event-1"); err != nil {
				t.Fatal(err)
			}
		} else {
			f.afterGather()
		}
		f.stopQueued()
		h := f.healthLoop(domain.OrchestratorModeV2)
		for range 20 {
			f.settle(h)
			f.now = f.now.Add(9 * time.Hour)
		}
		if got := f.get(rec.ID); len(f.delivery.sent) != 0 || got.DeliveryState != domain.ReportPending {
			t.Fatalf("%s: report = %s, submissions = %+v", state, got.DeliveryState, f.delivery.sent)
		}
		batch, err := f.coordinator.PreparePiggyback(f.ctx, f.orchestratorID())
		if err != nil || len(batch.Reports) != 1 || batch.Reports[0].ID != rec.ID {
			t.Fatalf("%s: the next message takes %+v, %v", state, batch.Reports, err)
		}
	}
}

// The worker saying it again is news: it wakes, and takes the stopped one along.
func TestARepeatOfAStoppedReportStillWakes(t *testing.T) {
	for _, state := range []domain.ReportState{domain.ReportDone, domain.ReportNeedsInput} {
		f := newFlow(t)
		worker := f.session(domain.KindWorker)
		f.report(worker, state, "the news")
		f.afterGather()
		f.stopQueued()
		f.report(worker, state, "the news")
		f.afterGather()
		if len(f.delivery.sent) != 1 || !strings.Contains(f.delivery.sent[0].message, "the news") {
			t.Fatalf("%s: submissions = %+v", state, f.delivery.sent)
		}
	}
}

// Another report from the same worker does not give a stopped stuck one a time to wake.
func TestALaterReportLeavesAStoppedStuckOneWaiting(t *testing.T) {
	f := newFlow(t)
	worker := f.session(domain.KindWorker)
	stuck := f.report(worker, domain.ReportStuck, "no credentials")
	f.afterGather()
	f.stopQueued()
	f.report(worker, domain.ReportCheckpoint, "found them")
	if got := f.get(stuck.ID); !got.AvailableAt.Equal(domain.ReportHeldUntil) || got.FilterReason != domain.ReportHeldStopped {
		t.Fatalf("stopped report is due at %v (%s)", got.AvailableAt, got.FilterReason)
	}
}

// What the orchestrator asked to be told with the report is still said.
func TestAStoppedReportKeepsTheFollowUpItFired(t *testing.T) {
	f := newFlow(t)
	worker := f.session(domain.KindWorker)
	if _, err := f.followUps().Create(f.ctx, CreateFollowUpInput{SessionID: f.orchestratorID(), WorkerID: worker, State: "done", Instruction: "review the schema"}); err != nil {
		t.Fatal(err)
	}
	f.report(worker, domain.ReportDone, "schema merged")
	f.runDue()
	f.stopQueued()
	if err := f.coordinator.DeliverEvent(f.ctx, "proj", "a routine is due", "event-1"); err != nil {
		t.Fatal(err)
	}
	if len(f.delivery.sent) != 1 || !strings.Contains(f.delivery.sent[0].message, "schema merged") || !strings.Contains(f.delivery.sent[0].message, "review the schema") {
		t.Fatalf("submissions = %+v", f.delivery.sent)
	}
}

// An unpause wake brings what the pause held, with the stopped report.
func TestAnUnpauseWakeTakesAStoppedReportAndWhatThePauseHeld(t *testing.T) {
	f := newFlow(t)
	first, second := f.session(domain.KindWorker), f.session(domain.KindWorker)
	f.report(first, domain.ReportNeedsInput, "which version?")
	f.afterGather()
	f.stopQueued()
	h := f.healthLoop(domain.OrchestratorModeV2)
	f.setPaused(true)
	f.report(second, domain.ReportNeedsInput, "which color?")
	f.settle(h)
	f.setPaused(false)
	f.settle(h)
	if len(f.delivery.sent) != 1 || !strings.Contains(f.delivery.sent[0].message, "which version?") || !strings.Contains(f.delivery.sent[0].message, "which color?") {
		t.Fatalf("submissions = %+v", f.delivery.sent)
	}
}
