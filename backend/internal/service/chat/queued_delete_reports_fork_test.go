package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// queuedReports is an orchestrator at work, with a worker whose reports ride on
// the messages queued behind that turn.
type queuedReports struct {
	*harness
	t       *testing.T
	worker  domain.SessionID
	quiet   *idleStore
	wakes   submitted
	reports *reportsvc.Coordinator
}

func newQueuedReports(t *testing.T) *queuedReports {
	t.Helper()
	return queueReportsOn(t, newHarness(t))
}

func queueReportsOn(t *testing.T, h *harness) *queuedReports {
	t.Helper()
	q := &queuedReports{
		harness: h, t: t,
		worker: otherSession(t, h.st, "Reporter", domain.SessionModeChat),
		quiet:  &idleStore{Store: h.st, idle: make(chan struct{})},
		wakes:  make(submitted, 4),
	}
	q.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: q.quiet, Delivery: q.wakes})
	h.svc.SetReportCoordinator(q.reports)
	q.send("running")
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	return q
}

func (q *queuedReports) report(note string) {
	q.t.Helper()
	now := time.Now().UTC()
	if _, err := q.st.CreateReport(context.Background(), domain.ReportRecord{
		ID: note, SessionID: q.worker, ProjectID: testProject, State: domain.ReportCheckpoint, Note: note,
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		q.t.Fatal(err)
	}
}

func (q *queuedReports) send(text string) string {
	q.t.Helper()
	turn, err := q.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: text, Origin: domain.MessageOriginHuman})
	if err != nil {
		q.t.Fatalf("send %q: %v", text, err)
	}
	return turn.ID
}

func (q *queuedReports) delete(turnID string) {
	q.t.Helper()
	if err := q.svc.CancelQueuedTurn(context.Background(), testSession, turnID); err != nil {
		q.t.Fatalf("delete: %v", err)
	}
}

// owes checks who has the report: the turn that delivered it, or "" for nobody yet.
func (q *queuedReports) owes(note, turnID string) {
	q.t.Helper()
	got, found, err := q.st.GetReport(context.Background(), note)
	want := domain.ReportAcknowledged
	if turnID == "" {
		want = domain.ReportPending
	}
	if err != nil || !found || got.DeliveryState != want || got.DeliveredTurnID != turnID {
		q.t.Fatalf("report %q = %s in turn %q, want %s in %q (err %v)", note, got.DeliveryState, got.DeliveredTurnID, want, turnID, err)
	}
}

func (q *queuedReports) finishRunningTurn() string {
	q.t.Helper()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	return q.conv.sentMessages()[1].Text
}

func TestDeletingAQueuedMessageThenSendingDeliversItsReportOnce(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first try")
	q.owes("tests pass", first)

	q.delete(first)
	q.owes("tests pass", "")

	second := q.send("second try")
	q.owes("tests pass", second)
	got := q.finishRunningTurn()
	if strings.Count(got, "tests pass") != 1 || !strings.HasPrefix(got, "second try\n\n<ao-worker-reports>") {
		t.Fatalf("the agent is sent %q", got)
	}
}

// With nothing else queued, the next wake carries it.
func TestDeletingTheOnlyQueuedMessageWakesForItsReport(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	only := q.send("only one")

	running, cancel := context.WithCancel(context.Background())
	done := q.reports.Start(running)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-q.quiet.idle:
	case <-time.After(5 * time.Second):
		t.Fatal("the coordinator never went idle")
	}

	q.delete(only)
	select {
	case message := <-q.wakes:
		if strings.Count(message, "tests pass") != 1 {
			t.Fatalf("wake = %q", message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no wake carried the deleted message's report")
	}
}

func TestDeletingTheLastQueuedMessageLeavesTheEarlierOnesReport(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	q.report("ready to merge")
	last := q.send("last")
	q.owes("ready to merge", last)

	q.delete(last)
	q.owes("tests pass", first)
	q.owes("ready to merge", "")

	third := q.send("third")
	q.owes("ready to merge", third)
	q.owes("tests pass", first)
}

// A delete that loses to dispatch is refused: the agent has the report.
func TestDeletingAMessageThatAlreadyStartedKeepsItsReportDelivered(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	q.finishRunningTurn()

	err := q.svc.CancelQueuedTurn(context.Background(), testSession, first)
	if !errors.Is(err, store.ErrQueuedTurnNotAvailable) {
		t.Fatalf("delete = %v, want the message gone from the queue", err)
	}
	q.owes("tests pass", first)
}

// sentTo counts how often note reached an agent.
func sentTo(note string, conversations ...*fakeConversation) int {
	n := 0
	for _, conv := range conversations {
		for _, message := range conv.sentMessages() {
			n += strings.Count(message.Text, note)
		}
	}
	return n
}

// Switching between chat and terminal drops the queue without sending it.
func TestAnInterfaceHandoffReturnsAQueuedMessagesReport(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	q.send("queued")

	if err := q.svc.PrepareChatHandoff(context.Background(), testSession, domain.SessionInterfaceTransitionInterrupt); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	q.owes("tests pass", "")

	q.svc.AbortChatHandoff(testSession)
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State.Terminal() })
	next := q.send("next")
	q.owes("tests pass", next)
	if got := sentTo("tests pass", q.conv); got != 1 {
		t.Fatalf("the agent got the report %d times", got)
	}
}

// So does switching agents now, while one is working.
func TestAForcedAgentSwitchReturnsAQueuedMessagesReport(t *testing.T) {
	h, _, driver := newEditHarness(t, false)
	q := queueReportsOn(t, h)
	q.report("tests pass")
	q.send("queued")

	result, err := q.svc.SwitchProviderReport(context.Background(), testSession, domain.ProviderSwitchRequest{
		TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "forced", Force: true,
	})
	if err != nil || result.CancelledQueued != 1 {
		t.Fatalf("switch = %+v, %v", result, err)
	}
	q.owes("tests pass", "")

	next := q.send("next")
	q.owes("tests pass", next)
	if got := sentTo("tests pass", q.conv, driver.fresh); got != 1 {
		t.Fatalf("the agents got the report %d times", got)
	}
}
