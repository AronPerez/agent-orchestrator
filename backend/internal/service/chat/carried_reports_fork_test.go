package chat_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/orchestratorevent"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

const timerText = "check the build"

// buildTimer is a timer of the orchestrator's, due from due on until it is marked
// as fired. A service that quits does not get to mark it.
type buildTimer struct {
	due   time.Time
	quits bool
	fired bool
}

func (b *buildTimer) DueEvents(_ context.Context, _ domain.ProjectID, at time.Time) ([]reportsvc.DueEvent, error) {
	if b.fired || at.Before(b.due) {
		return nil, nil
	}
	return []reportsvc.DueEvent{{Key: "follow_up:build", Text: timerText, Commit: func(context.Context, string) error {
		if b.quits {
			return errors.New("the service quit")
		}
		b.fired = true
		return nil
	}}}, nil
}

// afterEachTurn lets the agent finish what it has, with every timer and retry due.
func (q *queuedReports) afterEachTurn(wakes *reportWakes) {
	q.t.Helper()
	for _, turn := range []string{"provider-turn-1", "provider-turn-2", "provider-turn-3", "provider-turn-4"} {
		wakes.now = wakes.now.Add(time.Hour)
		wakes.retry()
		// A timer that is due wakes the orchestrator by itself.
		if err := wakes.reports.DeliverWake(context.Background(), testProject, reportsvc.WakeTrigger{Kind: domain.WakeTriggerFollowUp}, "timers"); err != nil {
			q.t.Fatal(err)
		}
		q.finishTurn(turn, 2)
		time.Sleep(20 * time.Millisecond)
	}
}

func (q *queuedReports) got(want int, note string, conversations ...*fakeConversation) {
	q.t.Helper()
	if len(conversations) == 0 {
		conversations = []*fakeConversation{q.conv}
	}
	if got := sentTo(note, conversations...); got != want {
		texts := []string{}
		for _, conversation := range conversations {
			texts = append(texts, conversation.sentTexts()...)
		}
		q.t.Fatalf("the agent got %q %d times, want %d: %q", note, got, want, texts)
	}
}

// The service quits between saving a message and saving that its report was
// delivered. A timer that comes due before the retry changes neither.
func TestAReportSavedBeforeARestartComesOnceWhenATimerIsDue(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			timer := &buildTimer{due: domain.ReportHeldUntil}
			q, wakes := savedBeforeARestart(t, send, timer)
			timer.due = wakes.now
			q.afterEachTurn(wakes)
			q.got(1, "tests pass")
			q.got(1, timerText)
		})
	}
}

// A timer that went out in the same message is not told again either, whether or
// not the service got to mark it as fired.
func TestATimerSavedWithAReportBeforeARestartComesOnce(t *testing.T) {
	for name, marked := range map[string]bool{"marked as fired": true, "not marked": false} {
		t.Run(name, func(t *testing.T) {
			timer := &buildTimer{quits: !marked}
			q, wakes := savedBeforeARestart(t, carriers["as its own wake"], timer)
			timer.quits = false
			q.afterEachTurn(wakes)
			q.got(1, "tests pass")
			q.got(1, timerText)
			if !timer.fired {
				t.Fatal("the timer is still due")
			}
		})
	}
}

// secondStop is a service that stops again while it recovers: it saves this many
// more things.
type secondStop struct {
	*store.Store
	timer *buildTimer
	saves int
}

func (s *secondStop) save() error {
	if s.saves == 0 {
		return errors.New("the service quit")
	}
	s.saves--
	return nil
}

func (s *secondStop) AcknowledgeCarriedReports(ctx context.Context, lane domain.ReportLane, turnID string, at time.Time) (int, error) {
	if err := s.save(); err != nil {
		return 0, err
	}
	return s.Store.AcknowledgeCarriedReports(ctx, lane, turnID, at)
}

func (s *secondStop) DueEvents(ctx context.Context, project domain.ProjectID, at time.Time) ([]reportsvc.DueEvent, error) {
	events, err := s.timer.DueEvents(ctx, project, at)
	for i, event := range events {
		events[i].Commit = func(ctx context.Context, turnID string) error {
			if err := s.save(); err != nil {
				return err
			}
			return event.Commit(ctx, turnID)
		}
	}
	return events, err
}

// The service can stop again in the middle of the recovery. Wherever that is, the
// start after it tells neither the report nor the timer twice.
func TestASecondStopDuringTheRecoveryTellsNothingTwice(t *testing.T) {
	for name, saves := range map[string]int{"before anything is saved": 0, "after the first save": 1} {
		t.Run(name, func(t *testing.T) {
			timer := &buildTimer{quits: true}
			q, _ := savedBeforeARestart(t, carriers["as its own wake"], timer)
			timer.quits = false
			stop := &secondStop{Store: q.st, timer: timer, saves: saves}
			second := newReportWakes(t, stop, q.svc)
			second.reports.SetEventSource(stop)
			_, err := second.reports.RunDue(context.Background())
			t.Logf("the recovery ended with: %v", err)

			third := newReportWakes(t, q.st, q.svc)
			third.reports.SetEventSource(timer)
			q.svc.SetReportCoordinator(third.reports)
			q.afterEachTurn(third)
			q.got(1, "tests pass")
			q.got(1, timerText)
		})
	}
}

// recordedWakes keeps the turn of each wake that is recorded as delivered with
// one report and this many timers.
type recordedWakes struct {
	turns  []string
	timers int
}

func (r *recordedWakes) ComposeWake(_ context.Context, in reportsvc.WakeInput) (reportsvc.Wake, bool) {
	text := in.Trigger.Text + "\n" + in.Batch.Render()
	for _, event := range in.Events {
		text += "\n" + event.Text
	}
	return reportsvc.Wake{Key: in.DeliveryID, Text: text, Input: in}, true
}

func (r *recordedWakes) WakeDelivered(_ context.Context, wake reportsvc.Wake, target domain.SessionID, turnID string) {
	if target == testSession && len(wake.Input.Batch.Reports) == 1 && len(wake.Input.Events) == r.timers {
		r.turns = append(r.turns, turnID)
	}
}

// The service quits before it records the wake that it saved in the chat. After
// the restart that wake is recorded, once. A typed message is no wake.
func TestAWakeSavedBeforeARestartIsRecordedOnce(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			q, wakes := savedBeforeARestart(t, send)
			saved := q.nextQueued()
			recorded := &recordedWakes{}
			wakes.reports.SetWakeComposer(recorded)
			wakes.retry()
			wakes.retry()
			want := []string{saved}
			if carrier == "with a typed message" {
				want = nil
			}
			if !slices.Equal(recorded.turns, want) {
				t.Fatalf("recorded wakes in %q, want %q", recorded.turns, want)
			}
		})
	}
}

// A wake for something else takes waiting reports along. Tried again after the
// restart, it tells neither twice.
func TestAnEventSavedWithAReportBeforeARestartComesOnce(t *testing.T) {
	routine := func(_ *queuedReports, wakes *reportWakes) error {
		return wakes.reports.DeliverEvent(context.Background(), testProject, "a routine is due", "event-1")
	}
	for name, want := range map[string]int{"alone": 0, "with a timer": 1} {
		t.Run(name, func(t *testing.T) {
			timer := &buildTimer{quits: true, fired: want == 0}
			q, wakes := savedBeforeARestart(t, routine, timer)
			timer.quits = false
			if err := routine(q, wakes); err != nil {
				t.Fatal(err)
			}
			q.afterEachTurn(wakes)
			q.got(1, "tests pass")
			q.got(1, "a routine is due")
			q.got(want, timerText)
		})
	}
}

// halfMarking saves the turn a timer was told in and quits before it closes the timer.
type halfMarking struct {
	*store.Store
	quits bool
}

func (s *halfMarking) CloseOrchestratorFollowUp(ctx context.Context, id string, status domain.FollowUpStatus, at time.Time) (bool, error) {
	if s.quits {
		return false, errors.New("the service quit")
	}
	return s.Store.CloseOrchestratorFollowUp(ctx, id, status, at)
}

func (s *halfMarking) RearmOrchestratorFollowUp(ctx context.Context, id string, dueAt time.Time) (bool, error) {
	if s.quits {
		return false, errors.New("the service quit")
	}
	return s.Store.RearmOrchestratorFollowUp(ctx, id, dueAt)
}

// The service can also quit after it marked the timers that went out, or halfway
// through, and before it saved the report as delivered. What went out with them is
// still not told again, and the wake is recorded once, with its timers.
func TestAWakeSavedWithMarkedTimersBeforeARestartComesOnce(t *testing.T) {
	ctx := context.Background()
	const routineText = "a routine is due"
	sends := map[string]func(*queuedReports, *reportWakes) error{
		"as its own wake": carriers["as its own wake"],
		"with an event": func(_ *queuedReports, wakes *reportWakes) error {
			return wakes.reports.DeliverEvent(ctx, testProject, routineText, "event-1")
		},
	}
	for timer, followUp := range map[string]domain.OrchestratorFollowUp{
		"a timer": {},
		"a nudge that repeats": {
			TargetKind: domain.FollowUpTargetUser, FireMode: domain.FollowUpUnlessEventBy, MatchEvent: domain.FollowUpUserReplied, MaxAttempts: 3,
		},
	} {
		followUp.ID, followUp.ProjectID, followUp.Kind, followUp.Instruction = "build", testProject, domain.FollowUpTimer, timerText
		for name, send := range sends {
			for marked, half := range map[string]bool{"marked": false, "half marked": true} {
				t.Run(timer+" "+name+", "+marked, func(t *testing.T) {
					q := newQueuedReports(t)
					due := q.now().Add(-time.Minute)                                  // before the message is saved
					followUp.DueAt, followUp.CreatedAt = due, due.Add(-100*time.Hour) // so the next nudge is days away
					if _, err := q.st.CreateOrchestratorFollowUp(ctx, followUp); err != nil {
						t.Fatal(err)
					}
					marking := &halfMarking{Store: q.st, quits: half}
					wakes := q.saveBeforeARestart(send, orchestratorevent.NewFilter(marking, nil, nil))
					marking.quits = false
					saved := q.nextQueued()
					recorded := &recordedWakes{timers: 1}
					wakes.reports.SetWakeComposer(recorded)

					if err := send(q, wakes); err != nil {
						t.Fatal(err)
					}
					q.afterEachTurn(wakes)

					q.got(1, "tests pass")
					q.got(1, timerText)
					if name == "with an event" {
						q.got(1, routineText)
					}
					if !slices.Equal(recorded.turns, []string{saved}) {
						t.Fatalf("recorded wakes in %q, want %q", recorded.turns, saved)
					}
				})
			}
		}
	}
}

// After the restart the report counts as delivered in the message the chat has.
// Taking that message back still gives the report back: a delete sends it again,
// and after a Stop it starts nothing and goes with the person's next message.
func TestAMessageCancelledAfterItsReportCountedGivesItBack(t *testing.T) {
	for carrier, send := range carriers {
		for name, cancel := range cancels {
			t.Run(name+" "+carrier, func(t *testing.T) {
				q, wakes := savedBeforeARestart(t, send)
				saved := q.nextQueued()
				wakes.retry()
				q.owes("tests pass", saved)
				cancel(q, saved)
				if name == "stopped" {
					for range 5 {
						wakes.now = wakes.now.Add(12 * time.Hour)
						wakes.retry()
					}
					q.sentCount(1)
					q.owes("tests pass", "")
				}
				q.arrivesOnce("tests pass", wakes)
			})
		}
	}
}

// restarted starts the service again. An agent that is gone has its messages closed.
func (q *queuedReports) restarted(kept bool) *fakeConversation {
	q.t.Helper()
	h, agent := q.restartKeepingAgent(q.t)
	h.conv, q.harness = agent, h
	if !kept {
		if err := q.st.SettleOrphanedTurns(context.Background(), testSession, "", time.Now().UTC()); err != nil {
			q.t.Fatal(err)
		}
	}
	return agent
}

// afterRestart lets the agent finish what it has, tries again whatever is due,
// and waits until sent messages reached the agent since the restart.
func (q *queuedReports) afterRestart(wakes *reportWakes, running string, sent int) {
	q.t.Helper()
	later := newReportWakes(q.t, q.st, q.svc)
	later.now = wakes.now
	q.svc.SetReportCoordinator(later.reports)
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: running, TurnState: domain.TurnStateCompleted})
	for _, turn := range []string{"provider-turn-11", "provider-turn-12"} {
		later.now = later.now.Add(time.Hour)
		later.retry()
		q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) >= sent })
		q.finishTurn(turn, sent)
		time.Sleep(20 * time.Millisecond)
	}
}

// The agent has not got the message when the service starts again. It gets it from
// the queue when it kept running. When it is gone the message is closed, and the
// report comes in a new one.
func TestAReportSavedBeforeARestartIsNeverLost(t *testing.T) {
	for carrier, send := range carriers {
		for name, kept := range map[string]bool{"the agent kept running": true, "the agent is gone": false} {
			for order, counted := range map[string]bool{"": false, ", report counted first": true} {
				t.Run(name+" "+carrier+order, func(t *testing.T) {
					q := queueReportsOn(t, chatWithALastingAgent(t))
					wakes := q.saveBeforeARestart(send)
					saved, before := q.nextQueued(), q.conv
					if counted {
						wakes.retry()
						q.owes("tests pass", saved)
					}
					agent := q.restarted(kept)
					if !kept {
						q.owes("tests pass", "")
					}
					q.afterRestart(wakes, "provider-turn-1", 1)
					q.got(1, "tests pass", before, agent)
				})
			}
		}
	}
}

// A message is marked as running, and those behind it in the batch as taken, a
// moment before the agent is asked. When the service quits in that moment the
// agent has none of them, so the report is sent again.
func TestAReportWhoseMessageWasNotSentYetAtTheRestartIsNotLost(t *testing.T) {
	for place, ahead := range map[string][]string{"first": nil, "behind another message": {"ahead of it"}} {
		for name, kept := range map[string]bool{"the agent kept running": true, "the agent is gone": false} {
			for order, retried := range map[string]bool{"closed first": false, "retried first": true} {
				t.Run(place+", "+name+", "+order, func(t *testing.T) {
					ctx := context.Background()
					q := queueReportsOn(t, chatWithALastingAgent(t))
					for _, text := range ahead {
						q.send(text)
					}
					wakes := q.saveBeforeARestart(carriers["with a typed message"])
					conversation, err := q.st.ConversationForSession(ctx, testSession)
					if err != nil {
						t.Fatal(err)
					}
					if batch, err := q.st.ClaimQueuedBatch(ctx, conversation.ID, true, 0, q.now()); err != nil || len(batch) != len(ahead)+1 {
						t.Fatalf("claimed %d messages, %v", len(batch), err)
					}
					if retried {
						wakes.retry()
					}
					before := q.conv
					agent := q.restarted(kept)
					q.afterRestart(wakes, "provider-turn-1", 1)
					q.got(1, "tests pass", before, agent)
				})
			}
		}
	}
}

// The agent took a batch with the report's message behind another one. After a
// restart the report does not come again.
func TestAReportInABatchTheAgentTookBeforeARestartComesOnce(t *testing.T) {
	for order, retried := range map[string]bool{"closed first": false, "retried first": true} {
		t.Run(order, func(t *testing.T) {
			q := queueReportsOn(t, chatWithALastingAgent(t))
			q.send("ahead of it")
			wakes := q.saveBeforeARestart(carriers["with a typed message"])
			q.finishTurn("provider-turn-1", 2)
			q.got(1, "tests pass")
			q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				turn, err := q.st.TurnByID(context.Background(), s.Messages[len(s.Messages)-1].TurnID)
				return err == nil && turn.State == domain.TurnStateCompleted
			})
			if retried {
				wakes.retry()
			}
			before := q.conv
			agent := q.restarted(true)
			q.afterRestart(wakes, "provider-turn-2", 0)
			q.got(1, "tests pass", before, agent)
		})
	}
}

// askedChat runs asked for each message, when its send is saved as tried and the
// agent is about to be asked.
type askedChat struct {
	*store.Store
	asked func(turnID string)
}

func (s *askedChat) MarkTurnProviderDeliveryAttempted(ctx context.Context, turnID string) error {
	err := s.Store.MarkTurnProviderDeliveryAttempted(ctx, turnID)
	if s.asked != nil {
		s.asked(turnID)
	}
	return err
}

// lookedForCarried runs looked once the retry knows which reports are in the chat.
type lookedForCarried struct {
	*store.Store
	looked func()
}

func (s *lookedForCarried) CarriedReports(ctx context.Context, lane domain.ReportLane) ([]domain.CarriedReports, error) {
	carried, err := s.Store.CarriedReports(ctx, lane)
	s.looked()
	return carried, err
}

// The retry after a restart can fall into the moment in which the agent is asked.
// Nobody knows its answer yet, so the report is still owed when that is a no.
func TestAReportRetriedWhileItsMessageIsRefusedAfterARestartStillComes(t *testing.T) {
	var chat *askedChat
	q := queueReportsOn(t, newHarnessWithConversationAndStore(t, nil, func(st *store.Store) chatsvc.Store {
		chat = &askedChat{Store: st}
		return chat
	}))
	wakes := q.saveBeforeARestart(carriers["with a typed message"])
	saved := q.nextQueued()
	answer := func(err error) {
		q.conv.mu.Lock()
		defer q.conv.mu.Unlock()
		q.conv.sendErr = err
	}
	retried := make(chan struct{})
	chat.asked = func(turnID string) {
		if turnID != saved {
			answer(nil)
			return
		}
		answer(refusedError{msg: "not now"})
		looked := make(chan struct{})
		retry := newReportWakes(t, &lookedForCarried{Store: q.st, looked: sync.OnceFunc(func() { close(looked) })}, q.svc)
		retry.now = wakes.now
		go func() {
			defer close(retried)
			if _, err := retry.reports.RunDue(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		<-looked
	}
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
		turn, err := q.st.TurnByID(context.Background(), saved)
		return err == nil && turn.State == domain.TurnStateFailed
	})
	<-retried
	wakes.now = wakes.now.Add(time.Hour)
	wakes.retry()
	q.send("go on")
	q.finishTurn("provider-turn-2", 2)
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return sentTo("go on", q.conv) == 1 })
	q.got(1, "tests pass")
}

func TestAQueuedSwitchThatFailsAfterRecoveryReturnsItsReport(t *testing.T) {
	h, _, driver := newEditHarness(t, false)
	q := queueReportsOn(t, h)
	wakes := q.saveBeforeARestart(func(q *queuedReports, _ *reportWakes) error {
		_, _, err := switchAndSend(context.Background(), q.harness, testSession,
			domain.ProviderSwitchRequest{TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "other-agent", QueueWhenBusy: true},
			ports.ChatUserMessage{Text: "for the other agent", ClientMessageID: "other", Origin: domain.MessageOriginHuman})
		return err
	})
	saved := q.nextQueued()
	wakes.retry()
	q.owes("tests pass", saved)

	driver.mu.Lock()
	driver.startErr = errProviderSwitchTarget
	resumed := driver.resumed["thread-1"]
	driver.mu.Unlock()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		turn, ok := turnByID(s, saved)
		return ok && turn.State == domain.TurnStateFailed
	})
	q.owes("tests pass", "")
	q.owes("tests pass", q.send("go on"))
	q.got(1, "tests pass", q.conv, resumed)
}
