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

// liveChat is a chatDelivery that also stops the running turn, as the daemon does.
type liveChat struct{ chatDelivery }

func (d liveChat) Interrupt(ctx context.Context, id domain.SessionID) error {
	err := d.svc.InterruptPreservingQueue(ctx, id)
	if errors.Is(err, chatsvc.ErrNoActiveTurn) {
		return nil
	}
	return err
}

func (d liveChat) MessagesHeld(ctx context.Context, id domain.SessionID, deliveryID string) (held, inChat bool, err error) {
	return d.svc.MessagesHeld(ctx, id, deliveryID)
}

func (d liveChat) MessagesHeldSince(ctx context.Context, id domain.SessionID, since time.Time) (bool, error) {
	return d.svc.MessagesHeldSince(ctx, id, since)
}

// reportWakes delivers reports into a chat, on a clock the test moves.
type reportWakes struct {
	t       *testing.T
	now     time.Time
	failed  int
	reports *reportsvc.Coordinator
}

func newReportWakes(t *testing.T, st reportsvc.DeliveryStore, svc *chatsvc.Service) *reportWakes {
	w := &reportWakes{t: t, now: time.Now().UTC().Add(time.Second)}
	w.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{
		Store: st, Delivery: liveChat{chatDelivery{svc: svc}}, Now: func() time.Time { return w.now }, Expiry: time.Hour,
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

func (q *queuedReports) stuck(id string, target domain.SessionID) {
	q.t.Helper()
	q.stuckAt(id, target, time.Now().UTC())
}

func (q *queuedReports) stuckAt(id string, target domain.SessionID, now time.Time) {
	q.t.Helper()
	if _, err := q.st.CreateReport(context.Background(), domain.ReportRecord{
		ID: id, SessionID: q.worker, ProjectID: testProject, TargetSessionID: target, State: domain.ReportStuck, Note: id,
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		q.t.Fatal(err)
	}
}

// A stuck report stops the running turn, but not one the person starts after the
// report had to wait for them. A later one stops a turn as usual.
func TestAStuckReportThatWaitedDoesNotStopThePersonsNextTurn(t *testing.T) {
	sendNow := func(q *queuedReports, held string) {
		if _, err := q.svc.PromoteQueuedTurn(context.Background(), testSession, held); err != nil {
			q.t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		parentWorker bool // the report goes to the worker that started its author
		act          func(q *queuedReports, held string)
	}{
		"orchestrator, send now":       {act: sendNow},
		"orchestrator, a new message":  {act: func(q *queuedReports, _ string) { q.send("go on") }},
		"parent worker, send now":      {parentWorker: true, act: sendNow},
		"parent worker, a new message": {parentWorker: true, act: func(q *queuedReports, _ string) { q.send("go on") }},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			var stops []string
			q.conv.onInterrupt = func(turn string) { stops = append(stops, turn) }
			var target domain.SessionID
			if tc.parentWorker {
				target = testSession
				record, _, err := q.st.GetSession(context.Background(), testSession)
				if err != nil {
					t.Fatal(err)
				}
				record.Kind = domain.KindWorker
				if err := q.st.UpdateSession(context.Background(), record); err != nil {
					t.Fatal(err)
				}
			}
			held := q.send("fix the login")
			q.failRunningTurn()
			q.stuck("cannot build", target)
			wakes := newReportWakes(t, q.st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			for range 150 { // 75 minutes, past the expiry
				wakes.retry()
			}
			q.sentCount(1)
			q.owes("cannot build", "")

			tc.act(q, held)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
			// A new service reads the same saved reports.
			later := newReportWakes(t, q.st, q.svc)
			later.now, wakes = wakes.now, later
			for range 10 {
				wakes.retry()
			}
			if len(stops) != 0 {
				t.Fatalf("the report stopped %q", stops)
			}
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return sentTo("cannot build", q.conv) == 1 })
			wakes.retry()
			if n := sentTo("cannot build", q.conv); n != 1 || wakes.failed != 0 {
				t.Fatalf("the agent got the report %d times, %d batches failed", n, wakes.failed)
			}

			// Whatever runs now is stopped by a stuck report nobody held up.
			if len(q.conv.sentMessages()) == 2 {
				q.send("one more thing")
			}
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-3"})
			q.stuck("still cannot build", target)
			wakes.now = time.Now().UTC().Add(time.Minute)
			wakes.retry()
			if len(stops) != 1 || stops[0] != "provider-turn-3" {
				t.Fatalf("a later stuck report stopped %q, want the running turn", stops)
			}
		})
	}
}

// crashingStore stops before it saves that a report was delivered.
type crashingStore struct{ *store.Store }

func (crashingStore) AcknowledgeReportBatch(context.Context, domain.ProjectID, string, time.Time, string) (int, error) {
	return 0, errors.New("the service stopped")
}

// A report that reached the chat before the service stopped is not one that waits:
// it is acknowledged, or the person's next message would bring it a second time.
func TestAReportRecordedBeforeACrashIsNotHeldAndSentAgain(t *testing.T) {
	for name, asleep := range map[string]bool{"live": false, "asleep": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			q := newQueuedReports(t)
			q.send("fix the login")
			q.send("update the docs")
			q.report("tests pass")
			crashed := newReportWakes(t, crashingStore{q.st}, q.svc)
			if _, err := crashed.reports.RunDue(ctx); err == nil {
				t.Fatal("the report was acknowledged")
			}
			if n, err := q.st.RequeueClaimedReports(ctx); err != nil || n != 1 {
				t.Fatalf("requeued %d reports, %v", n, err)
			}
			q.failRunningTurn()
			sleep := func(at *time.Time) {
				t.Helper()
				record, _, err := q.st.GetSession(ctx, testSession)
				if err != nil {
					t.Fatal(err)
				}
				if applied, err := q.st.SetSessionHibernated(ctx, testSession, record.Revision, at); err != nil || !applied {
					t.Fatalf("hibernate = %v, %v", applied, err)
				}
			}
			if asleep {
				now := time.Now().UTC()
				sleep(&now)
			}

			wakes := newReportWakes(t, q.st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			for range 3 {
				wakes.retry()
			}
			if err := q.svc.WaitForWake(ctx, testSession); err != nil {
				t.Fatal(err)
			}
			q.sentCount(1)
			snapshot := q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return true })
			recorded := ""
			for _, message := range snapshot.Messages {
				if strings.Contains(message.Text, "tests pass") {
					recorded += message.TurnID
				}
			}
			q.owes("tests pass", recorded)
			if asleep {
				if record, _, err := q.st.GetSession(ctx, testSession); err != nil || record.HibernatedAt == nil {
					t.Fatalf("the report woke the session, %v", err)
				}
				sleep(nil)
			}

			q.send("go on")
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) >= 2 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
			wakes.retry()
			time.Sleep(50 * time.Millisecond)
			if n := strings.Count(strings.Join(q.conv.sentTexts(), "\n"), "tests pass"); n != 1 {
				t.Fatalf("the agent got the report %d times: %q", n, q.conv.sentTexts())
			}
		})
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
	// Until its agent runs again, the saved chat says that they are held.
	if _, err := svc.Controller(testSession); !errors.Is(err, chatsvc.ErrNoController) {
		t.Fatalf("controller = %v, want none yet", err)
	}
	if held, _, err := svc.MessagesHeld(context.Background(), testSession, "report-1"); err != nil || !held {
		t.Fatalf("held with no agent = %v, %v", held, err)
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
