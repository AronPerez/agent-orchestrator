package chat_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// A second stuck report of a worker waits until the first one's window ends. When
// a turn fails in that time with a message of the person's queued, the turn they
// start next is theirs: the report must not stop it.
func TestAStuckReportWaitingOutItsWindowDoesNotStopThePersonsNextTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		parentWorker bool
		act          func(q *queuedReports, held string)
	}{
		"orchestrator, send now": {act: func(q *queuedReports, held string) {
			if _, err := q.svc.PromoteQueuedTurn(context.Background(), testSession, held); err != nil {
				q.t.Fatal(err)
			}
		}},
		"orchestrator, a new message": {act: func(q *queuedReports, _ string) { q.send("go on") }},
		"parent worker, send now": {parentWorker: true, act: func(q *queuedReports, held string) {
			if _, err := q.svc.PromoteQueuedTurn(context.Background(), testSession, held); err != nil {
				q.t.Fatal(err)
			}
		}},
		"parent worker, a new message": {parentWorker: true, act: func(q *queuedReports, _ string) { q.send("go on") }},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			var target domain.SessionID
			if tc.parentWorker {
				q.asWorker()
				target = testSession
			}
			var stops []string
			q.conv.onInterrupt = func(turn string) { stops = append(stops, turn) }
			wakes := newReportWakes(t, q.st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			q.stuck("cannot build", target)
			opened := wakes.now
			wakes.retry()
			if len(stops) != 1 {
				t.Fatalf("the first stuck report stopped %q", stops)
			}
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})

			held := q.send("fix the login")
			q.stuck("no disk space", target)
			wakes.retry() // waits out the window
			q.owes("no disk space", "")
			got, _, _ := q.st.GetReport(context.Background(), "no disk space")
			t.Logf("after the person typed: %s due %s after the window opened", got.DeliveryState, got.AvailableAt.Sub(opened))
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateFailed})
			q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[1].State == domain.TurnStateFailed })
			tc.act(q, held)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 3 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-3"})

			wakes.now = opened.Add(reportsvc.ReportInterruptWindow + time.Second)
			for range 10 {
				wakes.retry()
			}
			if len(stops) != 1 {
				t.Fatalf("the report stopped %q", stops[1:])
			}
		})
	}
}
