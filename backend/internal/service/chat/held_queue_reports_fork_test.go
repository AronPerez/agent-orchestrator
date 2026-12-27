package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// reportWakes delivers reports into a chat, on a clock the test moves.
type reportWakes struct {
	t       *testing.T
	now     time.Time
	failed  int
	reports *reportsvc.Coordinator
}

func newReportWakes(t *testing.T, st *store.Store, svc *chatsvc.Service) *reportWakes {
	w := &reportWakes{t: t, now: time.Now().UTC().Add(time.Second)}
	w.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{
		Store: st, Delivery: chatDelivery{svc: svc}, Now: func() time.Time { return w.now }, Expiry: time.Hour,
		OnBatchFailed: func(context.Context, reportsvc.PreparedBatch, error) { w.failed++ },
	})
	return w
}

// retry runs what is due now, then lets the next try become due.
func (w *reportWakes) retry() {
	w.t.Helper()
	if _, err := w.reports.RunDue(context.Background()); err != nil {
		w.t.Fatal(err)
	}
	w.now = w.now.Add(reportsvc.OrchestratorBusyRetry)
}

func (q *queuedReports) sentCount(want int) {
	q.t.Helper()
	time.Sleep(50 * time.Millisecond)
	if got := q.conv.sentTexts(); len(got) != want {
		q.t.Fatalf("sent to the agent = %q, want %d messages", got, want)
	}
}

// A report that finds the person's messages held after a failed turn waits with
// them, however long that is.
func TestAReportLeavesThePersonsHeldMessagesWaiting(t *testing.T) {
	q := newQueuedReports(t)
	q.send("fix the login")
	q.send("update the docs")
	q.failRunningTurn()
	q.report("tests pass")
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)

	for range 4 {
		wakes.retry()
	}
	wakes.now = wakes.now.Add(2 * time.Hour) // past the expiry
	wakes.retry()
	q.sentCount(1)
	q.owes("tests pass", "")
	if wakes.failed != 0 {
		t.Fatalf("%d batches counted as failed", wakes.failed)
	}
	// Nothing about it shows in the chat.
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Messages) == 3 })

	q.send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	wakes.retry()
	got := q.conv.sentTexts()[1]
	for _, once := range []string{"fix the login", "update the docs", "go on", "tests pass"} {
		if strings.Count(got, once) != 1 {
			t.Fatalf("the agent is sent %q, want %q once", got, once)
		}
	}
	if n := sentTo("tests pass", q.conv); n != 1 {
		t.Fatalf("the agent got the report %d times", n)
	}
}

// A stuck report also asks to stop the running turn, once in a while.
func TestAStuckReportWaitsWithHeldMessagesPastItsExpiry(t *testing.T) {
	q := newQueuedReports(t)
	q.send("first")
	q.failRunningTurn()
	now := time.Now().UTC()
	if _, err := q.st.CreateReport(context.Background(), domain.ReportRecord{
		ID: "stuck", SessionID: q.worker, ProjectID: testProject, State: domain.ReportStuck, Note: "stuck",
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	wakes := newReportWakes(t, q.st, q.svc)
	for range 150 { // 75 minutes
		wakes.retry()
	}
	q.sentCount(1)
	q.owes("stuck", "")
	if wakes.failed != 0 {
		t.Fatalf("%d batches counted as failed", wakes.failed)
	}
}

// "Send now" sends the held messages, and the report follows.
func TestAReportFollowsHeldMessagesThePersonSendsNow(t *testing.T) {
	q := newQueuedReports(t)
	first := q.send("first")
	q.failRunningTurn()
	q.report("tests pass")
	wakes := newReportWakes(t, q.st, q.svc)
	wakes.retry()
	q.sentCount(1)

	if _, err := q.svc.PromoteQueuedTurn(context.Background(), testSession, first); err != nil {
		t.Fatal(err)
	}
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	wakes.retry()
	q.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 3 })
	wakes.retry()
	if n := sentTo("tests pass", q.conv); n != 1 {
		t.Fatalf("the agent got the report %d times", n)
	}
}

// Deleting one held message moves its report to the next one, which stays held
// when a later report comes.
func TestAReportAfterDeletingAHeldMessageLeavesTheNextOneWaiting(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	second := q.send("second")
	q.failRunningTurn()
	q.delete(first)
	q.report("ready to merge")
	wakes := newReportWakes(t, q.st, q.svc)

	wakes.retry()
	q.carries(second, "second", "tests pass")
	q.owes("ready to merge", "")
	q.sentCount(1)

	// With nothing left waiting, the reports start a turn.
	q.delete(second)
	wakes.retry()
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return sentTo("ready to merge", q.conv) == 1 })
	wakes.retry()
	for _, note := range []string{"tests pass", "ready to merge"} {
		if n := sentTo(note, q.conv); n != 1 {
			t.Fatalf("the agent got %q %d times", note, n)
		}
	}
}

// Nobody is there to resume messages that AO sent itself, so a report still does.
func TestAReportReleasesHeldMessagesWhenNoneIsThePersons(t *testing.T) {
	q := newQueuedReports(t)
	if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
		t.Fatal(err)
	}
	q.failRunningTurn()
	q.report("tests pass")

	newReportWakes(t, q.st, q.svc).retry()
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	if got := q.conv.sentTexts()[1]; strings.Count(got, "CI failed") != 1 || strings.Count(got, "tests pass") != 1 {
		t.Fatalf("the agent is sent %q", got)
	}
}

// A subagent that finishes later is not the failed turn being made good.
func TestAReportLeavesMessagesHeldAfterALateSubagentTurn(t *testing.T) {
	q := newQueuedReports(t)
	q.send("first")
	q.failRunningTurn()
	q.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "child-turn", ProviderConversationID: "child-thread"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "child-turn", ProviderConversationID: "child-thread", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		for _, turn := range s.Turns {
			if turn.ProviderTurnID == "child-turn" {
				return turn.State == domain.TurnStateCompleted
			}
		}
		return false
	})
	q.report("tests pass")

	newReportWakes(t, q.st, q.svc).retry()
	q.sentCount(1)
	q.owes("tests pass", "")
}

// The hold is read from the saved turns, so a new service keeps it.
func TestAReportAfterARestartLeavesHeldMessagesWaiting(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")})
	agent := keptAgent()
	h := waiting.reconnect(t, agent)
	h.conv = agent.fakeConversation
	q := &queuedReports{harness: h, t: t, worker: otherSession(t, h.st, "Reporter", domain.SessionModeChat)}
	q.report("tests pass")
	wakes := newReportWakes(t, h.st, h.svc)
	h.svc.SetReportCoordinator(wakes.reports)

	wakes.retry()
	wakes.retry()
	assertNothingSent(t, agent.fakeConversation)
	q.owes("tests pass", "")

	q.send("fourth")
	got := awaitSentTexts(agent.fakeConversation, 1)
	if len(got) != 1 {
		t.Fatalf("sent to the agent = %q, want one input", got)
	}
	assertInOrderOnce(t, got, "second", "third", "fourth")
	if n := sentTo("tests pass", agent.fakeConversation); n != 1 {
		t.Fatalf("the agent got the report %d times", n)
	}
}

// After a restart the agent may be replaced while it is idle. A report that
// arrives while none runs must not have the next one start on the held messages.
func TestAReportWhileTheAgentIsReplacedLeavesHeldMessagesWaiting(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")})
	agent := keptAgent()
	svc, config, fresh, _ := waiting.replaceableDaemon(t, agent)
	record, _, err := waiting.st.GetSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	asleep := time.Now().UTC()
	if applied, err := waiting.st.SetSessionHibernated(context.Background(), testSession, record.Revision, &asleep); err != nil || !applied {
		t.Fatalf("hibernate = %v, %v", applied, err)
	}
	ctx := ports.WithHeldMessagesKept(context.Background())
	if turnID, err := svc.RelayChatTurnWithID(ctx, testSession, "tests pass", "report-1"); !errors.Is(err, ports.ErrMessagesHeld) {
		t.Fatalf("report = %q, %v, want it refused", turnID, err)
	}
	if err := svc.WaitForWake(context.Background(), testSession); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Controller(testSession); err == nil {
		t.Fatal("the refused report started the agent")
	}
	if _, err := svc.Start(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	assertNothingSent(t, agent.fakeConversation)
	assertNothingSent(t, fresh)
}
