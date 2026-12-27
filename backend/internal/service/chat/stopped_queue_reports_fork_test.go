package chat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// stopRunning presses Stop on the running turn; what then runs before the agent
// has stopped is during.
func (q *queuedReports) stopRunning(during func()) {
	q.t.Helper()
	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-1", during)
}

func (q *queuedReports) stopTurn(by domain.QueueStop, providerTurnID string, during func()) {
	q.t.Helper()
	if err := q.svc.Interrupt(ports.WithQueueStop(context.Background(), by), testSession); err != nil {
		q.t.Fatal(err)
	}
	q.advance(time.Second)
	during()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: providerTurnID, TurnState: domain.TurnStateInterrupted})
}

// stopHeld stops a queue that waits behind a usage limit, with nothing running.
func (q *queuedReports) stopHeld(by domain.QueueStop, turnID string) {
	q.t.Helper()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
		TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
	q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == domain.TurnStateFailed })
	if err := q.svc.InterruptTurn(ports.WithQueueStop(context.Background(), by), testSession, turnID); err != nil {
		q.t.Fatal(err)
	}
}

func (q *queuedReports) awaitClosed(turnID string) {
	q.t.Helper()
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool {
		turn, err := q.st.TurnByID(context.Background(), turnID)
		return err == nil && turn.State != domain.TurnStateQueued
	})
}

// reportTurn is the turn that carries the report note.
func (q *queuedReports) reportTurn(note string) string {
	q.t.Helper()
	got, found, err := q.st.GetReport(context.Background(), note)
	if err != nil || !found || got.DeliveredTurnID == "" {
		q.t.Fatalf("report %q = %+v, %v, want it queued in the chat", note, got, err)
	}
	return got.DeliveredTurnID
}

// Stop cancels the queued message, and the worker report with it waits again. It
// starts nothing, however long that is, and goes with the person's next message.
func TestStopKeepsTheReportOfAQueuedMessageForTheNextOne(t *testing.T) {
	for name, tc := range map[string]struct{ held, ownWake bool }{
		"turn running, with a message":    {},
		"turn running, as its own wake":   {ownWake: true},
		"nothing running, with a message": {held: true},
		"nothing running, own wake":       {held: true, ownWake: true},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			wakes := newReportWakes(t, q.st, q.svc)
			if tc.ownWake {
				wakes.retry()
			} else {
				q.send("and then this")
			}
			q.svc.SetReportCoordinator(wakes.reports)
			queued := q.reportTurn("tests pass")
			if tc.held {
				q.stopHeld(domain.QueueStoppedByPerson, queued)
			} else {
				q.stopRunning(func() {})
			}
			q.awaitClosed(queued)
			q.owes("tests pass", "")

			// A new service reads the same saved reports.
			wakes = newReportWakes(t, q.st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			for range 5 {
				wakes.retry()
				wakes.now = wakes.now.Add(12 * time.Hour)
			}
			q.sentCount(1)
			q.owes("tests pass", "")
			if wakes.failed != 0 {
				t.Fatalf("%d batches counted as failed", wakes.failed)
			}

			next := q.send("go on")
			q.owes("tests pass", next)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			if got := q.conv.sentTexts()[1]; strings.Count(got, "tests pass") != 1 {
				t.Fatalf("the agent is sent %q", got)
			}
		})
	}
}

// Stop spares what the person typed after it, which is then the next message.
func TestStopHandsTheReportToAMessageTypedAfterIt(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	before := q.send("before the stop")
	var after string
	q.stopRunning(func() { after = q.send("after the stop") })
	q.awaitClosed(before)
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.owes("tests pass", after)
	if got := q.conv.sentTexts()[1]; strings.Count(got, "tests pass") != 1 || domain.TypedText(got) != "after the stop" {
		t.Fatalf("the agent is sent %q", got)
	}
}

// A wake that happens anyway takes it along: one for another report, or an event.
func TestTheNextWakeTakesTheReportOfAStoppedMessage(t *testing.T) {
	for _, event := range []bool{false, true} {
		q := newQueuedReports(t)
		q.report("tests pass")
		wakes := newReportWakes(t, q.st, q.svc)
		wakes.retry()
		q.svc.SetReportCoordinator(wakes.reports)
		queued := q.reportTurn("tests pass")
		q.stopRunning(func() {})
		q.awaitClosed(queued)
		wakes.retry()
		q.sentCount(1)

		if event {
			if err := wakes.reports.DeliverEvent(context.Background(), testProject, "a routine is due", "event-1"); err != nil {
				t.Fatal(err)
			}
		} else {
			q.report("ready to merge")
			wakes.now = time.Now().UTC().Add(time.Minute)
			wakes.retry()
		}
		q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
		got := q.conv.sentTexts()[1]
		if strings.Count(got, "tests pass") != 1 || strings.Contains(got, "ready to merge") == event {
			t.Fatalf("event %v: the agent is sent %q", event, got)
		}
		if turnID := q.reportTurn("tests pass"); turnID == queued {
			t.Fatal("the report is still with the stopped message")
		}
	}
}

// One Stop cancels every queued message, and the next one takes all their reports.
func TestStopKeepsTheReportsOfEveryQueuedMessage(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	q.report("ready to merge")
	second := q.send("second")
	q.stopRunning(func() {})
	q.awaitClosed(first)
	q.awaitClosed(second)

	next := q.send("go on")
	q.owes("tests pass", next)
	q.owes("ready to merge", next)
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})

	// They wait again when that message is stopped too, with a newer one.
	q.report("review done")
	third := q.send("third")
	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
	q.awaitClosed(third)
	q.owes("review done", "")
	q.owes("tests pass", next)
}

// Nobody may come after a stop that no person pressed, so the report is sent by itself.
func TestAStopNobodyPressedSendsTheReportAgain(t *testing.T) {
	for name, stop := range map[string]func(q *queuedReports, queued string){
		"another session's, turn running": func(q *queuedReports, _ string) {
			q.stopTurn(domain.QueueStoppedBySession, "provider-turn-1", func() {})
		},
		"a caller that does not say who stops it": func(q *queuedReports, _ string) {
			if err := q.svc.Interrupt(context.Background(), testSession); err != nil {
				q.t.Fatal(err)
			}
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
		},
		"another session's, nothing running": func(q *queuedReports, queued string) { q.stopHeld(domain.QueueStoppedBySession, queued) },
		"a forced change of the running agent": func(q *queuedReports, _ string) {
			record, _, err := q.st.GetSession(context.Background(), testSession)
			if err != nil {
				q.t.Fatal(err)
			}
			result, err := q.svc.SwitchProviderReport(context.Background(), testSession, domain.ProviderSwitchRequest{
				TargetHarness: record.Harness, IdempotencyKey: "forced", PermissionMode: domain.PermissionModeAuto, Force: true,
			})
			if err != nil || !result.StoppedTurn {
				q.t.Fatalf("switch = %+v, %v", result, err)
			}
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			queued := q.send("and then this")
			q.startCoordinator()
			stop(q, queued)
			select {
			case message := <-q.wakes:
				if strings.Count(message, "tests pass") != 1 || strings.Contains(message, "and then this") {
					t.Fatalf("wake = %q", message)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no wake carried the stopped message's report")
			}
		})
	}
}

// Whoever else stops the same turn, the person wants nothing started.
func TestThePersonsStopCountsWithAnothersOfTheSameTurn(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	queued := q.send("and then this")
	if err := q.svc.Interrupt(context.Background(), testSession); err != nil {
		t.Fatal(err)
	}
	q.stopRunning(func() {})
	q.awaitClosed(queued)
	newReportWakes(t, q.st, q.svc).retry()
	q.sentCount(1)
	q.owes("tests pass", "")
}

// Stop ends a session's subagents and drops what they had, so their results do
// not come back and wake it. An agent switch leaves them running.
func TestAStopDropsTheResultsOfSubagentsButASwitchDoesNot(t *testing.T) {
	for by, want := range map[domain.QueueStop]domain.ReportDeliveryState{
		domain.QueueStoppedByPerson:  domain.ReportAcknowledged,
		domain.QueueStoppedBySession: domain.ReportAcknowledged,
		domain.QueueStoppedForSwitch: domain.ReportPending,
	} {
		q := newQueuedReports(t)
		q.subagent()
		q.stuck("subagent result", testSession)
		wakes := newReportWakes(t, q.st, q.svc)
		q.svc.SetReportCoordinator(wakes.reports)
		q.send("before it")
		wakes.now = wakes.now.Add(time.Minute)
		wakes.retry()
		queued := q.reportTurn("subagent result")
		q.stopTurn(by, "provider-turn-1", func() {})
		q.awaitClosed(queued)
		if got, _, err := q.st.GetReport(context.Background(), "subagent result"); err != nil || got.DeliveryState != want {
			t.Fatalf("stopped by %v: result = %s, %v, want %s", by, got.DeliveryState, err, want)
		}
	}
}

// subagent makes the reports filed from here on a subagent's results.
func (q *queuedReports) subagent() {
	q.t.Helper()
	child, err := q.st.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindSubagent, ParentSessionID: testSession, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
	})
	if err != nil {
		q.t.Fatal(err)
	}
	q.worker = child.ID
}

// A message typed after Stop takes no results of the subagents that Stop ended.
// A worker's report in the same wake is not lost with them: it follows by itself.
func TestAMessageTypedAfterStopGetsNoResultsOfStoppedSubagents(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		q := newQueuedReports(t)
		if mixed {
			q.stuck("cannot build", testSession)
		}
		q.subagent()
		q.stuck("subagent result", testSession)
		wakes := newReportWakes(t, q.st, q.svc)
		q.svc.SetReportCoordinator(wakes.reports)
		q.send("before it")
		wakes.now = wakes.now.Add(time.Minute)
		wakes.retry()
		queued := q.reportTurn("subagent result")
		var woken atomic.Bool // the coordinator, which else sleeps on
		q.st.OnMessagesUndelivered(func(domain.SessionID, time.Time) { woken.Store(true) })
		q.stopRunning(func() { q.send("after the stop") })
		q.awaitClosed(queued)
		q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
		q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
		if woken.Load() != mixed {
			t.Errorf("with a worker's report %v: coordinator woken %v", mixed, woken.Load())
		}
		q.conv.onInterrupt = func(id string) { t.Errorf("the report stopped %s", id) }
		wakes.now = wakes.now.Add(reportsvc.ReportInterruptWindow)
		wakes.retry()
		q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
		want := 2
		if mixed {
			want = 3
		}
		q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) >= want })
		q.sentCount(want)
		if results, reports := sentTo("subagent result", q.conv), sentTo("cannot build", q.conv); results != 0 || reports != want-2 {
			t.Fatalf("with a worker's report %v: the agent got %d results and %d reports: %q", mixed, results, reports, q.conv.sentTexts())
		}
	}
}

// reportTo files a report for target that stops no turn.
func (q *queuedReports) reportTo(id string, target domain.SessionID) {
	q.t.Helper()
	now := time.Now().UTC()
	if _, err := q.st.CreateReport(context.Background(), domain.ReportRecord{
		ID: id, SessionID: q.worker, ProjectID: testProject, TargetSessionID: target, State: domain.ReportCheckpoint, Note: id,
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		q.t.Fatal(err)
	}
}

// noAcknowledge is a service that quits once a wake is saved in the chat, before
// its reports are marked as delivered.
type noAcknowledge struct{ *store.Store }

func (noAcknowledge) AcknowledgeReportBatch(context.Context, domain.ProjectID, string, time.Time, string) (int, error) {
	return 0, errors.New("the service quit")
}

// The wake of a put-back report is known in the chat by its batch, so a report
// filed after a crash must not change that and have it sent twice.
func TestAStoppedReportIsSentOnceWhenTheServiceQuitsAfterItsWake(t *testing.T) {
	q := newQueuedReports(t)
	q.asWorker()
	q.reportTo("cannot build", testSession)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	wakes.retry()
	queued := q.reportTurn("cannot build")
	q.stopRunning(func() {})
	q.awaitClosed(queued)
	q.send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })

	quits := newReportWakes(t, noAcknowledge{q.st}, q.svc)
	quits.now = wakes.now
	if _, err := quits.reports.RunDue(context.Background()); err == nil {
		t.Fatal("the wake was acknowledged")
	}
	if n, err := q.st.RequeueClaimedReports(context.Background()); err != nil || n != 1 {
		t.Fatalf("recovered %d reports, %v", n, err)
	}
	q.reportTo("no disk space", testSession)
	wakes.now = wakes.now.Add(time.Minute)
	wakes.retry()
	wakes.retry()

	// The queue sends what waits in it as one message.
	q.finishTurn("provider-turn-2", 3)
	q.sentCount(3)
	if first, second := sentTo("cannot build", q.conv), sentTo("no disk space", q.conv); first != 1 || second != 1 {
		t.Fatalf("the agent got the reports %d and %d times: %q", first, second, q.conv.sentTexts())
	}
}

// countedClaims ends a coordinator that claims without end.
type countedClaims struct {
	*store.Store
	n int
}

func (c *countedClaims) ClaimPendingReportBatch(ctx context.Context, lane domain.ReportLane, token string, at time.Time) ([]domain.ReportRecord, error) {
	if c.n++; c.n > 10 {
		return nil, errors.New("claims without end")
	}
	return c.Store.ClaimPendingReportBatch(ctx, lane, token, at)
}

// A put-back report whose wake was submitted once must not keep the coordinator
// busy, nor a new report from its turn, while nothing can be delivered.
func TestAStoppedReportWhoseWakeWasSentLeavesOthersTheirTurn(t *testing.T) {
	for name, held := range map[string]bool{"the person's messages wait": true, "no orchestrator": false} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			wakes := newReportWakes(t, q.st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			wakes.retry()
			queued := q.reportTurn("tests pass")
			q.stopRunning(func() {})
			q.awaitClosed(queued)
			if err := newReportWakes(t, noAcknowledge{q.st}, q.svc).reports.DeliverEvent(context.Background(), testProject, "a routine is due", "event-1"); err == nil {
				t.Fatal("the wake was acknowledged")
			}
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
			var waiting string
			if held {
				waiting = q.send("update the docs")
			}
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateFailed})
			q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				for _, turn := range s.Turns {
					if turn.ProviderTurnID == "provider-turn-2" {
						return turn.State == domain.TurnStateFailed
					}
				}
				return false
			})
			if n, err := q.st.RequeueClaimedReports(context.Background()); err != nil || n != 1 {
				t.Fatalf("recovered %d reports, %v", n, err)
			}
			record, _, err := q.st.GetSession(context.Background(), testSession)
			if err != nil {
				t.Fatal(err)
			}
			record.IsTerminated = !held
			if err := q.st.UpdateSession(context.Background(), record); err != nil {
				t.Fatal(err)
			}

			q.report("ready to merge")
			claims := &countedClaims{Store: q.st}
			later := newReportWakes(t, claims, q.svc)
			if _, err := later.reports.RunDue(context.Background()); err != nil {
				t.Fatalf("%v after %d claims", err, claims.n)
			}
			q.sentCount(2)
			q.owes("ready to merge", "")

			// Once it can be delivered, it is.
			record.IsTerminated = false
			if err := q.st.UpdateSession(context.Background(), record); err != nil {
				t.Fatal(err)
			}
			if held {
				if _, err := q.svc.PromoteQueuedTurn(context.Background(), testSession, waiting); err != nil {
					t.Fatal(err)
				}
				q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 3 })
			}
			claims.n = 0
			later.now = later.now.Add(time.Hour)
			later.retry()
			q.reportTurn("ready to merge")
			// The put-back one still starts nothing, and goes with the next message.
			q.owes("tests pass", "")
			q.owes("tests pass", q.send("go on"))
		})
	}
}

// refusing is a chat that takes no wake, or takes only the notice of one.
type refusing struct {
	liveChat
	err    error
	notice string
}

func (r *refusing) Submit(_ context.Context, _ domain.SessionID, message, key string) (string, error) {
	if errors.Is(r.err, domain.ErrReportDeliveryTruncated) && strings.HasSuffix(key, ":recovery") {
		r.notice = message
		return "notice", nil
	}
	return "", r.err
}

func (r *refusing) runDue(q *queuedReports, now time.Time) {
	q.t.Helper()
	r.liveChat = liveChat{chatDelivery{svc: q.svc}}
	_, err := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: q.st, Delivery: r, Now: func() time.Time { return now }}).RunDue(context.Background())
	if (err == nil) != (r.notice != "") {
		q.t.Fatalf("run = %v with notice %q", err, r.notice)
	}
}

// followingReport is a put-back report in a worker's chat that is due with "go on".
func followingReport(t *testing.T) (*queuedReports, *reportWakes) {
	t.Helper()
	q := newQueuedReports(t)
	q.asWorker()
	q.reportTo("cannot build", testSession)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	wakes.retry()
	queued := q.reportTurn("cannot build")
	q.stopRunning(func() {})
	q.awaitClosed(queued)
	q.send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	return q, wakes
}

// Stop also holds a report whose wake was tried and refused. It still goes out.
func TestAStoppedReportWhoseWakeWasRefusedWaitsAgainAtTheNextStop(t *testing.T) {
	q, wakes := followingReport(t)
	(&refusing{err: errors.New("the agent is starting")}).runDue(q, wakes.now)
	last := q.send("one more thing")
	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
	q.awaitClosed(last)
	wakes.now = wakes.now.Add(12 * time.Hour)
	wakes.retry()
	q.sentCount(2)
	q.owes("cannot build", "")

	q.send("now really go on")
	wakes.retry()
	q.reportTurn("cannot build")
}

// The notice of a cut-off wake names the batch as "ao report show" finds it.
func TestTheNoticeOfACutOffStoppedReportNamesItsSavedBatch(t *testing.T) {
	q, wakes := followingReport(t)
	chat := &refusing{err: domain.ErrReportDeliveryTruncated}
	chat.runDue(q, wakes.now)
	got, _, err := q.st.GetReport(context.Background(), "cannot build")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(chat.notice, "ao report show "+got.DeliveryBatchID) {
		t.Fatalf("notice = %q, saved batch %q", chat.notice, got.DeliveryBatchID)
	}
}

// finishTurn completes a turn and waits until sent messages reached the agent.
func (q *queuedReports) finishTurn(providerTurnID string, sent int) {
	q.t.Helper()
	q.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: providerTurnID},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: providerTurnID, TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) >= sent })
}

// Stop can land right after a message was accepted and before that message lets
// the put-back reports go. The later Stop counts.
func TestAStopRightAfterAMessageKeepsItsReportsWaiting(t *testing.T) {
	running := ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"}
	stopped := ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateInterrupted}
	press := func(q *queuedReports) {
		if err := q.svc.Interrupt(ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson), testSession); err != nil {
			q.t.Error(err)
		}
		q.advance(time.Second)
	}
	for name, tc := range map[string]struct {
		before, during, after func(q *queuedReports)
	}{
		"the turn has ended": {during: func(q *queuedReports) {
			q.conv.emit(running)
			press(q)
			q.conv.emit(stopped)
			q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool {
				return s.Turns[len(s.Turns)-1].State == domain.TurnStateInterrupted
			})
		}},
		"the turn is still ending": {
			during: func(q *queuedReports) { q.conv.emit(running); press(q) },
			after: func(q *queuedReports) {
				q.conv.emit(stopped)
				q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool {
					return s.Turns[len(s.Turns)-1].State == domain.TurnStateInterrupted
				})
			},
		},
		"nothing was running": {
			before: func(q *queuedReports) {
				if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
					q.t.Fatal(err)
				}
				q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
				q.conv.emit(running)
			},
			during: func(q *queuedReports) {
				q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2",
					TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
				q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool {
					return s.Turns[len(s.Turns)-2].State == domain.TurnStateFailed
				})
				conversation, err := q.st.ConversationForSession(context.Background(), testSession)
				if err != nil {
					q.t.Error(err)
				}
				queued, err := q.st.NextQueuedTurn(context.Background(), conversation.ID)
				if err != nil {
					q.t.Error(err)
				}
				if err := q.svc.InterruptTurn(ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson), testSession, queued.TurnID); err != nil {
					q.t.Error(err)
				}
				q.advance(time.Second)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			q.stuck("cannot build", testSession)
			wakes := newReportWakes(t, q.st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			wakes.retry()
			queued := q.reportTurn("cannot build")
			q.stopRunning(func() {})
			q.awaitClosed(queued)
			if tc.before != nil {
				tc.before(q)
			}

			first := true
			q.svc.SetOrchestratorUserMessage(func(context.Context, domain.SessionRecord) (string, func(string)) {
				return "", func(string) {
					if first {
						first = false
						tc.during(q)
					}
				}
			})
			q.send("go on")
			wakes.now = wakes.now.Add(12 * time.Hour)
			wakes.retry()
			if tc.after != nil {
				tc.after(q)
			}
			wakes.retry()
			q.sentCount(2)
			q.owes("cannot build", "")

			q.send("now really go on")
			wakes.retry()
			q.reportTurn("cannot build")
		})
	}
}

// sendRoute and relayedChat are the parts of the session service and of its chat
// that a message sent from a session needs.
type sendRoute struct {
	controllers.SessionService
	manager *sessionmanager.Manager
	st      *store.Store
}

func (s sendRoute) GetRecord(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error) {
	record, _, err := s.st.GetSession(ctx, id)
	return record, err
}

func (s sendRoute) SendWithDeliveryState(ctx context.Context, id domain.SessionID, message string, attachment *ports.SpawnAttachment, options ports.MessageDeliveryOptions) (ports.MessageDeliveryState, error) {
	return s.manager.SendWithDeliveryState(ctx, id, message, attachment, options)
}

type relayedChat struct {
	sessionmanager.ChatLauncher
	svc *chatsvc.Service
}

func (c relayedChat) RelaySessionChatTurn(ctx context.Context, id domain.SessionID, text, clientMessageID string, options ports.MessageDeliveryOptions) (string, error) {
	return c.svc.RelaySessionChatTurn(ctx, id, text, clientMessageID, options)
}

// post sends body to a route of the chat, from session if that is not empty.
func (q *queuedReports) post(route string, session domain.SessionID, body map[string]any) {
	q.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		q.t.Fatal(err)
	}
	manager := sessionmanager.New(sessionmanager.Deps{Store: q.st, Chat: relayedChat{svc: q.svc}})
	router := httpd.NewRouterWithControl(config.Config{}, slog.New(slog.DiscardHandler), nil,
		httpd.APIDeps{Conversations: q.svc, Sessions: sendRoute{manager: manager, st: q.st}}, httpd.ControlDeps{})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+string(testSession)+"/"+route, bytes.NewReader(raw))
	request.Header.Set("Content-Type", "application/json")
	if session != "" {
		request.Header.Set(caller.Header, string(session))
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code/100 != 2 {
		q.t.Fatalf("%s = %d %s", route, response.Code, response.Body)
	}
}

// A message from another agent leaves a stopped report waiting, by whichever
// route it is sent. The person's next message brings the report, or the next report does.
func TestAnotherAgentsMessageLeavesTheStoppedReportWaiting(t *testing.T) {
	routes := map[string]func(q *queuedReports){
		"ao send": func(q *queuedReports) {
			q.post("send", q.worker, map[string]any{"message": "main is green", "senderSessionId": q.worker})
		},
		"ao send --steer": func(q *queuedReports) {
			q.post("conversation/steer-or-send", q.worker, map[string]any{"text": "main is green", "clientMessageId": "steer-1", "senderSessionId": q.worker})
		},
		"the app's send route": func(q *queuedReports) {
			q.post("conversation/messages", q.worker, map[string]any{"text": "main is green"})
		},
	}
	for route, sendAsAgent := range routes {
		for _, parentWorker := range []bool{true, false} {
			for _, byPerson := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, worker's chat %v, then the person %v", route, parentWorker, byPerson), func(t *testing.T) {
					q := newQueuedReports(t)
					var target domain.SessionID
					if parentWorker {
						q.asWorker()
						target = testSession
					}
					q.reportTo("cannot build", target)
					wakes := newReportWakes(t, q.st, q.svc)
					q.svc.SetReportCoordinator(wakes.reports)
					wakes.retry()
					queued := q.reportTurn("cannot build")
					q.stopRunning(func() {})
					q.awaitClosed(queued)

					sendAsAgent(q)
					q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
					q.finishTurn("provider-turn-2", 2)
					for range 5 {
						wakes.retry()
						wakes.now = wakes.now.Add(12 * time.Hour)
					}
					q.sentCount(2)
					q.owes("cannot build", "")
					if got := q.conv.sentTexts()[1]; !strings.Contains(got, "main is green") || strings.Contains(got, "cannot build") {
						t.Fatalf("the agent is sent %q", got)
					}

					if byPerson {
						q.post("conversation/messages", "", map[string]any{"text": "go on"})
					} else {
						q.reportTo("ready to merge", target)
					}
					wakes.retry()
					if q.reportTurn("cannot build") == queued {
						t.Fatal("the report is still with the stopped message")
					}
				})
			}
		}
	}
}

func (q *queuedReports) asWorker() {
	q.t.Helper()
	record, _, err := q.st.GetSession(context.Background(), testSession)
	if err != nil {
		q.t.Fatal(err)
	}
	record.Kind = domain.KindWorker
	if err := q.st.UpdateSession(context.Background(), record); err != nil {
		q.t.Fatal(err)
	}
}

// A worker's messages take no reports along. After Stop, those of the workers it
// started follow the person's next message, and wait again at the next Stop.
func TestInAParentWorkersChatAStoppedReportFollowsTheNextMessage(t *testing.T) {
	q := newQueuedReports(t)
	q.asWorker()
	q.stuck("cannot build", testSession)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	wakes.retry() // It stops the running turn and is queued behind it.
	queued := q.reportTurn("cannot build")
	q.stopRunning(func() {})
	q.awaitClosed(queued)
	quiet := func() {
		t.Helper()
		sent := len(q.conv.sentMessages())
		for range 5 {
			wakes.retry()
			wakes.now = wakes.now.Add(12 * time.Hour)
		}
		q.sentCount(sent)
		q.owes("cannot build", "")
	}
	quiet()

	// Queued behind the message, never ahead of it, and stopping nothing.
	stops := 0
	q.conv.onInterrupt = func(string) { stops++ }
	q.send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	wakes.retry()
	queued = q.reportTurn("cannot build")
	if sent := q.conv.sentTexts(); len(sent) != 2 || !strings.HasPrefix(sent[1], "go on") || strings.Contains(sent[1], "cannot build") || stops != 0 {
		t.Fatalf("the agent is sent %q, %d turns stopped", sent, stops)
	}

	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
	q.awaitClosed(queued)
	quiet()

	// If the message's turn fails with another of the person's waiting, it waits with that one.
	q.send("try again")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 3 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-3"})
	held := q.send("and the docs")
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-3", TurnState: domain.TurnStateFailed})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		for _, turn := range s.Turns {
			if turn.ProviderTurnID == "provider-turn-3" {
				return turn.State == domain.TurnStateFailed
			}
		}
		return false
	})
	quiet()

	if _, err := q.svc.PromoteQueuedTurn(context.Background(), testSession, held); err != nil {
		t.Fatal(err)
	}
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 4 })
	wakes.retry()
	q.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-4"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-4", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 5 })
	wakes.retry()
	if n := sentTo("cannot build", q.conv); n != 1 || wakes.failed != 0 {
		t.Fatalf("the agent got the report %d times, %d batches failed", n, wakes.failed)
	}
}

// The orchestrator gets the report of a worker whose own parent has ended, and
// keeps it after a Stop.
func TestStopKeepsAReportThatFirstWentToAnEndedParent(t *testing.T) {
	q := newQueuedReports(t)
	parent := otherSession(t, q.st, "Parent", domain.SessionModeChat)
	record, _, err := q.st.GetSession(context.Background(), parent)
	if err != nil {
		t.Fatal(err)
	}
	record.IsTerminated = true
	if err := q.st.UpdateSession(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	q.stuck("cannot build", parent)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	wakes.retry()
	queued := q.reportTurn("cannot build")
	q.stopRunning(func() {})
	q.awaitClosed(queued)
	wakes.retry()
	q.owes("cannot build", "")

	next := q.send("go on")
	q.owes("cannot build", next)
}

// Stop again before the report has followed the message: it waits again too.
func TestASecondStopAlsoHoldsAReportThatWasAboutToFollow(t *testing.T) {
	q := newQueuedReports(t)
	q.asWorker()
	q.stuck("cannot build", testSession)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	wakes.retry()
	queued := q.reportTurn("cannot build")
	q.stopRunning(func() {})
	q.awaitClosed(queued)

	q.send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	last := q.send("one more thing")
	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
	q.awaitClosed(last)
	wakes.now = wakes.now.Add(12 * time.Hour)
	wakes.retry()
	q.sentCount(2)
	q.owes("cannot build", "")
}

// A report that waited after a Stop is on its way again with the next message.
// If that one is lost too, and not to a person's Stop, the report is due.
func TestAReportThatWaitedAfterAStopIsDueWhenItsNextMessageIsLost(t *testing.T) {
	for name, lose := range map[string]func(q *queuedReports, queued string){
		"another session's stop": func(q *queuedReports, _ string) {
			q.stopTurn(domain.QueueStoppedBySession, "provider-turn-2", func() {})
		},
		"deleted": func(q *queuedReports, queued string) { q.delete(queued) },
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			queued := q.send("and then this")
			q.stopRunning(func() {})
			q.awaitClosed(queued)
			if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
				t.Fatal(err)
			}
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
			q.owes("tests pass", "")
			next := q.send("go on")
			q.owes("tests pass", next)
			q.startCoordinator()

			lose(q, next)
			select {
			case message := <-q.wakes:
				if strings.Count(message, "tests pass") != 1 {
					t.Fatalf("wake = %q", message)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no wake carried the report")
			}
		})
	}
}

// A message typed after the second Stop is one the report may follow.
func TestAMessageTypedAfterTheSecondStopStillBringsTheReport(t *testing.T) {
	q := newQueuedReports(t)
	q.asWorker()
	q.stuck("cannot build", testSession)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	wakes.retry()
	queued := q.reportTurn("cannot build")
	q.stopRunning(func() {})
	q.awaitClosed(queued)
	if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
		t.Fatal(err)
	}
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() { q.send("go on") })
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 3 })
	wakes.retry()
	q.reportTurn("cannot build")
}
