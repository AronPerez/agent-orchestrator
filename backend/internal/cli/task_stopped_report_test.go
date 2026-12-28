package cli

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

// Stop on a queued message that carries a worker's report gives the report back,
// so the goal waits for the next message to bring it and never reads failed.
func TestAGoalWaitsForAReportWhoseQueuedMessageWasStopped(t *testing.T) {
	ctx := context.Background()
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.settle("goal", domain.TurnStateCompleted, "")
	batch := w.report(id)

	want := func(step, status string, state domain.SwarmState) {
		t.Helper()
		got, record := w.status(), w.sweep()
		if got.Status != status || record.State != state {
			t.Errorf("%s: status = %s (%s), record = %s (%s), want %s and %s", step, got.Status, got.Reason, record.State, record.Reason, status, state)
		}
	}

	w.turn(w.boss, w.goalIn, "person", "typed", "something else")
	queueTaskMessage(t, w.store, w.boss, w.goalIn, domain.ConversationMessage{
		ID: "message-report", ClientMessageID: batch.IdempotencyKey(), Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: batch.Render(),
	}, "report", "", w.tick())
	_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.tick(), "report")
	w.must(err)
	want("the report waits in the queue", taskStatusRunning, domain.SwarmOpen)

	w.must(w.store.CancelQueuedTurns(ctx, w.goalIn.ID, w.tick(), w.now, "", domain.QueueStoppedByPerson))
	w.settle("person", domain.TurnStateInterrupted, "")
	want("the person pressed Stop", taskStatusRunning, domain.SwarmOpen)

	claimed, err := w.store.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "repo"}, "again", w.tick())
	w.must(err)
	if len(claimed) != 1 || claimed[0].ID != batch.Reports[0].ID {
		t.Fatalf("the next message claims %+v, want the stopped report %s", claimed, batch.Reports[0].ID)
	}
	next := reportsvc.PreparedBatch{ProjectID: "repo", Token: "again", Reports: claimed}
	w.turn(w.boss, w.goalIn, "next", "typed-next", next.AppendToUserMessage("go on"))
	_, err = w.store.AcknowledgeReportBatch(ctx, "repo", "again", w.tick(), "next")
	w.must(err)
	want("the next message brings the report", taskStatusRunning, domain.SwarmOpen)
	w.settle("next", domain.TurnStateCompleted, "")
	want("the orchestrator dealt with it", taskStatusDone, domain.SwarmDone)
}
