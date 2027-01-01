package chat_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// atAccept runs between once: a message is saved in the chat, and the worker
// reports it carries are not saved as delivered yet.
type atAccept struct {
	*store.Store
	between func()
}

func (s *atAccept) AcknowledgeReportBatch(ctx context.Context, project domain.ProjectID, token string, at time.Time, turnID string) (int, error) {
	if between := s.between; between != nil {
		s.between = nil
		between()
	}
	return s.Store.AcknowledgeReportBatch(ctx, project, token, at, turnID)
}

// carriers are the two ways a report gets into the chat.
var carriers = map[string]func(q *queuedReports, wakes *reportWakes) error{
	"with a typed message": func(q *queuedReports, _ *reportWakes) error {
		_, err := q.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: "and then this", Origin: domain.MessageOriginHuman})
		return err
	},
	"as its own wake": func(_ *queuedReports, wakes *reportWakes) error {
		_, err := wakes.reports.RunDue(context.Background())
		return err
	},
}

// cancels are the two ways a person takes a queued message back.
var cancels = map[string]func(q *queuedReports, turnID string){
	"deleted": func(q *queuedReports, turnID string) { q.delete(turnID) },
	"stopped": func(q *queuedReports, turnID string) {
		q.stopRunning(func() {})
		q.awaitClosed(turnID)
	},
}

// savedBeforeARestart is a service started again after it stopped with a message
// in the chat and the report it carries not saved as delivered.
func savedBeforeARestart(t *testing.T, send func(*queuedReports, *reportWakes) error, timers ...reportsvc.DueEventSource) (*queuedReports, *reportWakes) {
	t.Helper()
	q := newQueuedReports(t)
	return q, q.saveBeforeARestart(send, timers...)
}

func (q *queuedReports) saveBeforeARestart(send func(*queuedReports, *reportWakes) error, timers ...reportsvc.DueEventSource) *reportWakes {
	q.t.Helper()
	q.report("tests pass")
	quits, wakes := newReportWakes(q.t, crashingStore{q.st}, q.svc), newReportWakes(q.t, q.st, q.svc)
	for _, timer := range timers {
		quits.reports.SetEventSource(timer)
		wakes.reports.SetEventSource(timer)
	}
	q.svc.SetReportCoordinator(quits.reports)
	if err := send(q, quits); err == nil {
		q.t.Fatal("the report was saved as delivered")
	}
	if n, err := q.st.RequeueClaimedReports(context.Background()); err != nil || n != 1 {
		q.t.Fatalf("recovered %d reports, %v", n, err)
	}
	q.svc.SetReportCoordinator(wakes.reports)
	return wakes
}

func (q *queuedReports) nextQueued() string {
	q.t.Helper()
	conversation, err := q.st.ConversationForSession(context.Background(), testSession)
	if err != nil {
		q.t.Fatal(err)
	}
	queued, err := q.st.NextQueuedTurn(context.Background(), conversation.ID)
	if err != nil {
		q.t.Fatal(err)
	}
	return queued.TurnID
}

// arrivesOnce lets the running turn end, sends one more message and gives the
// report every chance to be sent.
func (q *queuedReports) arrivesOnce(note string, wakes *reportWakes) {
	q.t.Helper()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	q.send("go on")
	for i, turn := range []string{"provider-turn-2", "provider-turn-3", "provider-turn-4"} {
		wakes.now = wakes.now.Add(time.Hour)
		wakes.retry()
		if i == 0 {
			q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) >= 2 })
		}
		q.finishTurn(turn, 2)
	}
	if got := sentTo(note, q.conv); got != 1 {
		q.t.Fatalf("the agent got the report %d times: %q", got, q.conv.sentTexts())
	}
}

// The message is saved before its reports are saved as delivered. One that is
// cancelled in between must still give them back.
func TestAMessageCancelledWhileItIsAcceptedGivesItsReportBack(t *testing.T) {
	for carrier, send := range carriers {
		for name, cancel := range cancels {
			t.Run(name+" "+carrier, func(t *testing.T) {
				q := newQueuedReports(t)
				q.report("tests pass")
				st := &atAccept{Store: q.st}
				wakes := newReportWakes(t, st, q.svc)
				q.svc.SetReportCoordinator(wakes.reports)
				st.between = func() {
					// The API names no turn before the report is delivered.
					if got, _, err := q.st.GetReport(context.Background(), "tests pass"); err != nil || got.DeliveredTurnID != "" {
						t.Errorf("report = %s in turn %q, %v", got.DeliveryState, got.DeliveredTurnID, err)
					}
					cancel(q, q.nextQueued())
				}
				if err := send(q, wakes); err != nil {
					t.Fatal(err)
				}
				q.arrivesOnce("tests pass", wakes)
			})
		}
	}
}

// Stop ends the subagents too, so their results stay behind here as well.
func TestAStopWhileAWakeIsAcceptedDropsTheResultsOfSubagents(t *testing.T) {
	q := newQueuedReports(t)
	q.subagent()
	q.stuck("subagent result", testSession)
	st := &atAccept{Store: q.st}
	wakes := newReportWakes(t, st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	q.send("before it")
	st.between = func() {
		q.stopRunning(func() {})
		q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			return s.Turns[len(s.Turns)-1].State == domain.TurnStateInterrupted
		})
	}
	wakes.now = wakes.now.Add(time.Minute)
	wakes.retry()
	if st.between != nil {
		t.Fatal("no wake carried the result")
	}
	if got, _, err := q.st.GetReport(context.Background(), "subagent result"); err != nil || got.DeliveryState != domain.ReportAcknowledged {
		t.Fatalf("result = %s, %v, want it left behind", got.DeliveryState, err)
	}
	q.sentCount(1)
}

// So must one dropped because the agent went away.
func TestAMessageDroppedWhileItIsAcceptedGivesItsReportBack(t *testing.T) {
	for carrier, send := range carriers {
		for name, drop := range map[string]func(q *queuedReports){
			"closed": func(q *queuedReports) { stopChat(q.t, q.svc, testSession) },
			"moved to the terminal": func(q *queuedReports) {
				if err := q.svc.PrepareChatHandoff(context.Background(), testSession, domain.SessionInterfaceTransitionInterrupt); err != nil {
					q.t.Fatal(err)
				}
			},
		} {
			t.Run(name+" "+carrier, func(t *testing.T) {
				q := newQueuedReports(t)
				q.report("tests pass")
				st := &atAccept{Store: q.st}
				wakes := newReportWakes(t, st, q.svc)
				q.svc.SetReportCoordinator(wakes.reports)
				st.between = func() { drop(q) }
				if err := send(q, wakes); err != nil {
					t.Logf("send: %v", err)
				}
				q.owes("tests pass", "")
			})
		}
	}
}

// The next message takes the report, and keeps it when the first one's delivery
// is saved late.
func TestAReportMovedWhileItsMessageIsAcceptedStaysWithTheNextOne(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			st := &atAccept{Store: q.st}
			wakes := newReportWakes(t, st, q.svc)
			plain := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: q.st, Delivery: q.wakes})
			q.svc.SetReportCoordinator(wakes.reports)
			var next string
			st.between = func() {
				q.svc.SetReportCoordinator(plain) // the wake's coordinator is busy with it
				first := q.nextQueued()
				next = q.send("second")
				q.delete(first)
				q.svc.SetReportCoordinator(wakes.reports)
			}
			if err := send(q, wakes); err != nil {
				t.Fatal(err)
			}
			q.carries(next, "second", "tests pass")
			q.arrivesOnce("tests pass", wakes)
		})
	}
}

// A service that stops between the two saves starts again with the message in the
// chat and its report waiting. Cancelling the message then must not lose it: the
// retry of a wake finds that message and would count the report as delivered.
func TestAMessageCancelledAfterARestartGivesItsReportBack(t *testing.T) {
	for carrier, send := range carriers {
		for name, cancel := range cancels {
			t.Run(name+" "+carrier, func(t *testing.T) {
				q, wakes := savedBeforeARestart(t, send)
				cancel(q, q.nextQueued())
				wakes.retry()
				q.arrivesOnce("tests pass", wakes)
			})
		}
	}
}

// cancelledInTheRetry has the message cancelled in the middle of a retry, right
// before or after its report is counted as delivered.
type cancelledInTheRetry struct {
	*store.Store
	before, after func()
}

func (s *cancelledInTheRetry) AcknowledgeCarriedReports(ctx context.Context, lane domain.ReportLane, turnID string, at time.Time) (int, error) {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	counted, err := s.Store.AcknowledgeCarriedReports(ctx, lane, turnID, at)
	if after := s.after; after != nil && counted > 0 {
		s.after = nil
		after()
	}
	return counted, err
}

// The retry after a restart may be on its way when the saved message is
// cancelled. The report then comes in a message of its own.
func TestAMessageCancelledDuringTheRetryGivesItsReportOnce(t *testing.T) {
	for carrier, send := range carriers {
		for moment, before := range map[string]bool{"before its report is counted": true, "after": false} {
			t.Run(carrier+", "+moment, func(t *testing.T) {
				q, wakes := savedBeforeARestart(t, send)
				saved := q.nextQueued()
				st := &cancelledInTheRetry{Store: q.st}
				if cancel := func() { q.delete(saved) }; before {
					st.before = cancel
				} else {
					st.after = cancel
				}
				retry := newReportWakes(t, st, q.svc)
				retry.now = wakes.now.Add(time.Minute)
				retry.retry()
				if st.before != nil || st.after != nil {
					t.Fatal("the message was not cancelled")
				}
				q.arrivesOnce("tests pass", wakes)
			})
		}
	}
}

// Nothing is cancelled after the restart: the agent gets the saved message, and
// the report does not come again.
func TestAReportSavedBeforeARestartReachesTheAgent(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			q, wakes := savedBeforeARestart(t, send)
			for _, turn := range []string{"provider-turn-1", "provider-turn-2", "provider-turn-3"} {
				wakes.now = wakes.now.Add(time.Hour)
				wakes.retry()
				q.finishTurn(turn, 2)
			}
			q.got(1, "tests pass")
		})
	}
}

// failingChat is a chat whose store refuses one step of handing a message over.
type failingChat struct {
	*store.Store
	step atomic.Value
}

func (s *failingChat) refuse(step string) error {
	if s.step.Load() == step {
		return errors.New("database is full")
	}
	return nil
}

func (s *failingChat) MarkTurnDispatching(ctx context.Context, turnID string) error {
	if err := s.refuse("dispatching"); err != nil {
		return err
	}
	return s.Store.MarkTurnDispatching(ctx, turnID)
}

func (s *failingChat) MarkTurnProviderDeliveryAttempted(ctx context.Context, turnID string) error {
	if err := s.refuse("attempted"); err != nil {
		return err
	}
	return s.Store.MarkTurnProviderDeliveryAttempted(ctx, turnID)
}

func (s *failingChat) MarkTurnProviderDeliveryAccepted(ctx context.Context, turnID string) error {
	if err := s.refuse("accepted"); err != nil {
		return err
	}
	return s.Store.MarkTurnProviderDeliveryAccepted(ctx, turnID)
}

// Every way a send can fail after its message was saved gives the report back,
// as it did before the message was saved with a note of it.
func TestASendThatFailsAfterItsMessageWasSavedReleasesTheReport(t *testing.T) {
	refused := func(q *queuedReports, _ *failingChat) {
		q.conv.mu.Lock()
		defer q.conv.mu.Unlock()
		q.conv.sendErr = errors.New("provider unavailable")
	}
	at := func(step string) func(*queuedReports, *failingChat) {
		return func(_ *queuedReports, chat *failingChat) { chat.step.Store(step) }
	}
	for name, fail := range map[string]func(q *queuedReports, chat *failingChat){
		"before the agent is asked": at("dispatching"),
		"right before the agent":    at("attempted"),
		"the agent refuses":         refused,
		"after the agent took it":   at("accepted"),
		"with the messages it waits on": func(q *queuedReports, chat *failingChat) {
			parked := ports.WithParked(context.Background())
			if _, err := q.svc.RelayChatTurn(parked, testSession, "CI failed"); err != nil {
				q.t.Fatal(err)
			}
			refused(q, chat)
		},
	} {
		for carrier, send := range carriers {
			t.Run(name+" "+carrier, func(t *testing.T) {
				var chat *failingChat
				h := newHarnessWithConversationAndStore(t, nil, func(st *store.Store) chatsvc.Store {
					chat = &failingChat{Store: st}
					return chat
				})
				q := queueReportsOn(t, h)
				q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
				q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == domain.TurnStateCompleted })
				q.report("tests pass")
				wakes := newReportWakes(t, q.st, q.svc)
				q.svc.SetReportCoordinator(wakes.reports)
				fail(q, chat)
				if err := send(q, wakes); err == nil && carrier == "with a typed message" {
					t.Fatal("the send did not fail")
				}
				q.owes("tests pass", "")
			})
		}
	}
}

// A sleeping chat saves the message without its agent.
func TestAMessageDeletedWhileASleepingChatAcceptsItGivesItsReportBack(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			ctx := context.Background()
			q := newQueuedReports(t)
			q.report("tests pass")
			record, _, err := q.st.GetSession(ctx, testSession)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if applied, err := q.st.SetSessionHibernated(ctx, testSession, record.Revision, &now); err != nil || !applied {
				t.Fatalf("hibernate = %v, %v", applied, err)
			}
			// Still waking when the message is deleted.
			q.svc.SetWakeCallback(func(ctx context.Context, _ domain.SessionID) error { <-ctx.Done(); return ctx.Err() })
			st := &atAccept{Store: q.st}
			wakes := newReportWakes(t, st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			deleted := ""
			st.between = func() {
				deleted = q.nextQueued()
				q.delete(deleted)
			}
			if err := send(q, wakes); err != nil {
				t.Fatal(err)
			}
			got, _, err := q.st.GetReport(ctx, "tests pass")
			if err != nil || deleted == "" || got.DeliveredTurnID == deleted {
				t.Fatalf("report = %s in turn %q, %v, want it away from the deleted %q", got.DeliveryState, got.DeliveredTurnID, err, deleted)
			}
		})
	}
}
