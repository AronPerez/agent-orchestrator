package chat_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// wakingChat is a chat that went to sleep and that a message is waking. The wake
// waits at each point until the test lets it go on.
type wakingChat struct {
	*harness
	t     *testing.T
	agent *fakeConversation
	holds map[string]*wakeHold
	// saving, when set, runs just before a message is saved.
	saving func(text string)
	// saved, when set, runs once a message is saved and before Send goes on.
	saved func()
	// emptied, when set, runs once a look at the queue finds nothing in it.
	emptied func()
	// changing, when set, runs just before a press changes the queue.
	changing func()
	// resuming, when set, runs while the agent loads. Its error is the agent's.
	resuming func() error
	nativeID string
}

type savedMessages struct {
	*sqlite.Store
	w *wakingChat
}

func (s savedMessages) AppendUserMessage(ctx context.Context, conversationID string, session domain.SessionID, generation string, msg domain.ConversationMessage, turnID string, now time.Time) (bool, error) {
	if s.w.saving != nil {
		s.w.saving(msg.Text)
	}
	created, err := s.Store.AppendUserMessage(ctx, conversationID, session, generation, msg, turnID, now)
	if s.w.saved != nil {
		s.w.saved()
	}
	return created, err
}

func (s savedMessages) ListQueuedBatch(ctx context.Context, conversationID string, limit int) ([]domain.QueuedTurn, error) {
	queued, err := s.Store.ListQueuedBatch(ctx, conversationID, limit)
	if errors.Is(err, domain.ErrNoQueuedTurn) && s.w.emptied != nil {
		s.w.emptied()
	}
	return queued, err
}

func (s savedMessages) CancelQueuedTurns(ctx context.Context, conversationID string, cutoff, now time.Time, harness domain.AgentHarness, by domain.QueueStop) error {
	if s.w.changing != nil {
		s.w.changing()
	}
	return s.Store.CancelQueuedTurns(ctx, conversationID, cutoff, now, harness, by)
}

func (s savedMessages) CancelQueuedTurnByID(ctx context.Context, conversationID, turnID string, now time.Time) error {
	if s.w.changing != nil {
		s.w.changing()
	}
	return s.Store.CancelQueuedTurnByID(ctx, conversationID, turnID, now)
}

type wakeHold struct {
	reached chan struct{}
	goOn    func()
	passed  <-chan struct{}
}

func newWakeHold() *wakeHold {
	passed := make(chan struct{})
	return &wakeHold{reached: make(chan struct{}), goOn: sync.OnceFunc(func() { close(passed) }), passed: passed}
}

const (
	beforeTheAgentStarts = "before the agent has started"
	beforeTheQueueIsSent = "after the agent has started"
)

func newWakingChat(t *testing.T) *wakingChat {
	t.Helper()
	h, old := settledHibernationHarness(t, domain.TurnStateCompleted)
	if asleep, err := h.svc.HibernateChat(context.Background(), testSession); err != nil || !asleep {
		t.Fatalf("hibernate = %v, %v", asleep, err)
	}
	h.advance(time.Second)
	w := &wakingChat{harness: h, t: t, agent: newFakeConversation(), nativeID: old.ProviderConversationID(), holds: map[string]*wakeHold{
		beforeTheAgentStarts: newWakeHold(), beforeTheQueueIsSent: newWakeHold(),
	}}
	w.agent.turnSeq = 1
	var ids atomic.Int32
	w.svc = chatsvc.New(chatsvc.Options{
		Store: savedMessages{h.st, w}, Reader: fullSnapshotReader(h.st), Sessions: h.st,
		Drivers: fakeRegistry{driver: fakeDriver{resume: func(ports.ChatResumeConfig) (ports.ChatConversation, error) {
			if w.resuming != nil {
				if err := w.resuming(); err != nil {
					return nil, err
				}
			}
			return w.agent, nil
		}}},
		Activity: h.activity, Log: slog.New(slog.DiscardHandler), Now: h.now,
		NewID: func() string { return fmt.Sprintf("waking-%d", ids.Add(1)) },
	})
	t.Cleanup(func() { w.release(); _ = w.svc.Stop(context.Background(), testSession) })
	hold := func(point string) {
		close(w.holds[point].reached)
		<-w.holds[point].passed
	}
	w.svc.SetWakeCallback(func(ctx context.Context, id domain.SessionID) error {
		hold(beforeTheAgentStarts)
		record, _, err := h.st.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if cleared, err := h.st.SetSessionHibernated(ctx, id, record.Revision, nil); err != nil || !cleared {
			return fmt.Errorf("clear hibernation = %v, %w", cleared, err)
		}
		if _, err := w.svc.Start(ctx, chatsvc.StartConfig{
			SessionID: id, ProjectID: testProject, Harness: domain.HarnessCodex,
			WorkspacePath: t.TempDir(), ProviderConversationID: old.ProviderConversationID(),
		}); err != nil {
			return err
		}
		hold(beforeTheQueueIsSent)
		return nil
	})
	return w
}

func (w *wakingChat) send(text string) string {
	w.t.Helper()
	turn, err := w.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: text, Origin: domain.MessageOriginHuman})
	if err != nil {
		w.t.Fatalf("send %q = %+v, %v", text, turn, err)
	}
	return turn.ID
}

func (w *wakingChat) press(turnID string) error {
	return w.svc.InterruptTurn(ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson), testSession, turnID)
}

func (w *wakingChat) goesOnTo(point string) {
	w.t.Helper()
	w.holds[beforeTheAgentStarts].goOn()
	w.awaitHeld(point)
}

func (w *wakingChat) release() {
	for _, hold := range w.holds {
		hold.goOn()
	}
}

func (w *wakingChat) awaitHeld(point string) {
	w.t.Helper()
	select {
	case <-w.holds[point].reached:
	case <-time.After(5 * time.Second):
		w.t.Fatalf("the wake did not come to %q", point)
	}
}

// queuesUntil has the first message wake the chat and the second wait behind it,
// and returns the first with the wake held at point.
func (w *wakingChat) queuesUntil(point, first, second string) string {
	w.t.Helper()
	turn := w.send(first)
	w.awaitHeld(beforeTheAgentStarts)
	w.send(second) // Not later: a message to a running agent sends what waits.
	if point != beforeTheAgentStarts {
		w.goesOnTo(point)
	}
	return turn
}

// gets checks what the agent is sent once it is awake.
func (w *wakingChat) gets(want ...string) {
	w.t.Helper()
	w.release()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (w.svc.WaitForWake(context.Background(), testSession) != nil || len(w.agent.sentTexts()) < len(want)) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := w.agent.sentTexts(); !slices.Equal(got, want) {
		w.t.Errorf("the agent was sent %q, want %q", got, want)
	}
}

func TestAMessageDeletedWhileItsChatWakesIsNotSent(t *testing.T) {
	for _, point := range []string{beforeTheAgentStarts, beforeTheQueueIsSent} {
		t.Run(point, func(t *testing.T) {
			w := newWakingChat(t)
			deleted := w.queuesUntil(point, "wrong chat", "right one")

			if err := w.svc.CancelQueuedTurn(context.Background(), testSession, deleted); err != nil {
				t.Errorf("delete: %v", err)
			}
			w.gets("right one")
		})
	}
}

// The desktop names the message it stops, the phone does not. A Stop also ends
// the subagents, whoever stopped the queue.
func TestAStopWhileAChatWakesStopsWhatWaits(t *testing.T) {
	for _, point := range []string{beforeTheAgentStarts, beforeTheQueueIsSent} {
		for _, named := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, message named %v", point, named), func(t *testing.T) {
				w := newWakingChat(t)
				stopped := w.queuesUntil(point, "first", "second")
				if !named {
					stopped = ""
				}

				ctx, cleanups := ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson), 0
				err := w.svc.InterruptTurnWithCleanup(ctx, testSession, stopped, func() error { cleanups++; return nil })
				if err != nil || cleanups != 1 {
					t.Errorf("stop = %v with %d cleanups, want 1", err, cleanups)
				}
				w.advance(time.Second)
				w.send("typed after the stop")
				w.gets("typed after the stop")
			})
		}
	}
}

func TestAStopWithNothingWaitingAnswersAsBefore(t *testing.T) {
	w := newWakingChat(t)
	snapshot, err := w.svc.Snapshot(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.press(""); !errors.Is(err, chatsvc.ErrNoController) {
		t.Errorf("stop with nothing queued = %v", err)
	}
	if err := w.press(snapshot.Turns[0].ID); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
		t.Errorf("stop of a finished turn = %v", err)
	}
	deleted := w.queuesUntil(beforeTheAgentStarts, "first", "second")
	if err := w.svc.CancelQueuedTurn(context.Background(), testSession, deleted); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := w.press(deleted); !errors.Is(err, chatsvc.ErrTurnAlreadyStopped) {
		t.Errorf("stop of a deleted message = %v", err)
	}
	if err := w.press("no such turn"); err == nil {
		t.Error("stop of an unknown turn succeeded")
	}
	w.goesOnTo(beforeTheQueueIsSent)
	if err := w.press(deleted); !errors.Is(err, chatsvc.ErrTurnAlreadyStopped) {
		t.Errorf("stop of a deleted message once the agent runs = %v", err)
	}
	w.gets("second")
}

// A Stop is for the agent the person sees: it leaves a queued switch to another
// agent, and says so when aimed at a message behind it. An unnamed one takes all.
func TestAStopWhileAChatWakesKeepsAQueuedSwitchToAnotherAgent(t *testing.T) {
	w := newWakingChat(t)
	ctx := context.Background()
	first := w.send("first")
	w.awaitHeld(beforeTheAgentStarts)
	conversation, err := w.st.ConversationForSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range []struct{ id, provider string }{{"switch", `{"targetHarness":"claude-code"}`}, {"behind", ""}} {
		w.advance(time.Millisecond)
		if _, err := w.st.AppendUserMessage(ctx, conversation.ID, testSession, "", domain.ConversationMessage{
			ID: turn.id + "-message", Text: turn.id, Origin: domain.MessageOriginHuman, ProviderSwitchJSON: turn.provider,
		}, turn.id, w.now()); err != nil {
			t.Fatal(err)
		}
	}
	states := func(want ...domain.TurnState) {
		t.Helper()
		for i, id := range []string{first, "switch", "behind"} {
			if turn, err := w.st.TurnByID(ctx, id); err != nil || turn.State != want[i] {
				t.Errorf("%s is %s, want %s (err %v)", id, turn.State, want[i], err)
			}
		}
	}
	if err := w.press("behind"); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
		t.Errorf("stop of a message behind the switch = %v", err)
	}
	states(domain.TurnStateInterrupted, domain.TurnStateQueued, domain.TurnStateQueued)
	if err := w.press(""); err != nil {
		t.Errorf("unnamed stop: %v", err)
	}
	states(domain.TurnStateInterrupted, domain.TurnStateInterrupted, domain.TurnStateInterrupted)
	w.gets()
}

// askedReports records which messages were to bring the reports of a stopped one.
type askedReports struct {
	*sqlite.Store
	turns []string
}

func (s *askedReports) MakeStoppedReportsDue(ctx context.Context, target domain.SessionID, turnID string, at time.Time) (int, error) {
	s.turns = append(s.turns, turnID)
	return s.Store.MakeStoppedReportsDue(ctx, target, turnID, at)
}

// A Stop can come while a message is still being accepted. The message then
// brings no reports, also when an agent has registered in between.
func TestAStopWithoutAnAgentKeepsReportsFromFollowingTheStoppedMessage(t *testing.T) {
	for _, registers := range []bool{false, true} {
		t.Run(fmt.Sprintf("an agent registers in between %v", registers), func(t *testing.T) {
			w := newWakingChat(t)
			asked := &askedReports{Store: w.st}
			w.svc.SetReportCoordinator(reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: asked, Delivery: make(submitted, 4)}))
			first := w.send("first")
			w.awaitHeld(beforeTheAgentStarts)
			w.saved = func() {
				if err := w.press(""); err != nil {
					t.Errorf("stop: %v", err)
				}
				if registers {
					w.goesOnTo(beforeTheQueueIsSent)
				}
			}
			w.send("second")
			w.saved = nil
			if !slices.Equal(asked.turns, []string{first}) {
				t.Errorf("reports were asked to follow %q, want only the message sent before the Stop, %q", asked.turns, first)
			}
			w.advance(time.Second)
			w.send("typed after the stop")
			if len(asked.turns) != 2 {
				t.Errorf("a message typed after the Stop asked for no reports: %q", asked.turns)
			}
			w.gets("typed after the stop")
		})
	}
}

// Nothing else wakes a quiet coordinator for a report its message gave back.
func TestDeletingTheLastMessageOfASleepingChatSendsItsReportAgain(t *testing.T) {
	w := newWakingChat(t)
	record, _, err := w.st.GetSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	record.Kind = domain.KindOrchestrator // Only its messages take reports along.
	if err := w.st.UpdateSession(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	q := &queuedReports{
		harness: w.harness, t: t, worker: otherSession(t, w.st, "Reporter", domain.SessionModeChat),
		quiet: &idleStore{Store: w.st, idle: make(chan struct{})}, wakes: make(submitted, 4),
	}
	q.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: q.quiet, Delivery: q.wakes})
	w.svc.SetReportCoordinator(q.reports)
	q.report("tests pass")
	carrier := q.send("wrong chat")
	w.awaitHeld(beforeTheAgentStarts)
	q.carries(carrier, "wrong chat", "tests pass")
	q.startCoordinator()

	q.delete(carrier)
	select {
	case <-q.wakes:
	case <-time.After(5 * time.Second):
		t.Fatal("the report was not sent again")
	}
}

// Every state in which a chat takes or keeps messages with no agent running.
func TestMessagesCanBeDeletedAndStoppedWheneverNoAgentRunsForThem(t *testing.T) {
	ctx := context.Background()
	send := func(t *testing.T, svc *chatsvc.Service, id domain.SessionID, text string) string {
		t.Helper()
		turn, err := svc.Send(ctx, id, ports.ChatUserMessage{Text: text, Origin: domain.MessageOriginHuman})
		if err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
		return turn.ID
	}
	// failsToStart has the start after stop fail once both messages wait.
	failsToStart := func(stop func(*harness) (bool, error)) func(*testing.T) (*chatsvc.Service, *sqlite.Store, domain.SessionID, []string) {
		return func(t *testing.T) (*chatsvc.Service, *sqlite.Store, domain.SessionID, []string) {
			h, _ := settledHibernationHarness(t, domain.TurnStateCompleted)
			queued, failed := make(chan struct{}), make(chan struct{})
			h.svc.SetWakeCallback(func(ctx context.Context, id domain.SessionID) error {
				defer close(failed)
				<-queued
				record, _, err := h.st.GetSession(ctx, id)
				if err == nil {
					_, err = h.st.SetSessionHibernated(ctx, id, record.Revision, nil)
				}
				return errors.Join(err, errors.New("no such binary"))
			})
			if stopped, err := stop(h); err != nil || !stopped {
				t.Fatalf("stop the agent = %v, %v", stopped, err)
			}
			turns := []string{send(t, h.svc, testSession, "first"), send(t, h.svc, testSession, "second")}
			close(queued)
			<-failed
			_ = h.svc.WaitForWake(ctx, testSession)
			time.Sleep(20 * time.Millisecond)
			return h.svc, h.st, testSession, turns
		}
	}
	for name, setUp := range map[string]func(*testing.T) (*chatsvc.Service, *sqlite.Store, domain.SessionID, []string){
		"going to sleep": func(t *testing.T) (*chatsvc.Service, *sqlite.Store, domain.SessionID, []string) {
			h, old := settledHibernationHarness(t, domain.TurnStateCompleted)
			closing, slept := make(chan struct{}), make(chan struct{})
			old.started, old.release = make(chan struct{}), closing
			h.svc.SetWakeCallback(func(context.Context, domain.SessionID) error { return errors.New("not in this test") })
			go func() { defer close(slept); _, _ = h.svc.HibernateChat(ctx, testSession) }()
			<-old.started
			t.Cleanup(func() { close(closing); <-slept })
			return h.svc, h.st, testSession, []string{send(t, h.svc, testSession, "first"), send(t, h.svc, testSession, "second")}
		},
		"kept after an update": failsToStart(func(h *harness) (bool, error) { return h.svc.HibernateChatForUpdate(ctx, testSession) }),
		"kept after a launch setting change": failsToStart(func(h *harness) (bool, error) {
			return h.svc.RestartForLaunchChange(ctx, testSession)
		}),
		"moving to another account": func(t *testing.T) (*chatsvc.Service, *sqlite.Store, domain.SessionID, []string) {
			st, id := openProvisioningStore(t, domain.SessionProvisionReady)
			svc := provisioningService(t, st)
			startAccountMove(t, st, id, domain.SessionInterfaceTransitionSourceStopped)
			return svc, st, id, []string{send(t, svc, id, "first"), send(t, svc, id, "second")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st, id, turns := setUp(t)
			if err := svc.CancelQueuedTurn(ctx, id, turns[0]); err != nil {
				t.Errorf("delete: %v", err)
			}
			if err := svc.InterruptTurn(ports.WithQueueStop(ctx, domain.QueueStoppedByPerson), id, turns[1]); err != nil {
				t.Errorf("stop: %v", err)
			}
			for i, want := range []domain.TurnState{domain.TurnStateCancelled, domain.TurnStateInterrupted} {
				if turn, err := st.TurnByID(ctx, turns[i]); err != nil || turn.State != want {
					t.Errorf("message %d is %s, want %s (err %v)", i+1, turn.State, want, err)
				}
			}
		})
	}
}

func TestAPlainlyStoppedChatStillRefusesDeleteAndStop(t *testing.T) {
	h, _ := settledHibernationHarness(t, domain.TurnStateCompleted)
	ctx := context.Background()
	conversation, err := h.st.ConversationForSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Stop(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.AppendUserMessage(ctx, conversation.ID, testSession, h.ctrl.Generation(), domain.ConversationMessage{
		ID: "left-message", Text: "left", Origin: domain.MessageOriginHuman,
	}, "left", h.now()); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.CancelQueuedTurn(ctx, testSession, "left"); !errors.Is(err, chatsvc.ErrNoController) {
		t.Errorf("delete = %v", err)
	}
	if err := h.svc.InterruptTurn(ctx, testSession, "left"); !errors.Is(err, chatsvc.ErrNoController) {
		t.Errorf("stop = %v", err)
	}
}

// An agent that comes up while a press changes the queue waits for the change.
func TestAnAgentThatStartsDuringADeleteOrAStopGetsWhatIsLeft(t *testing.T) {
	for name, press := range map[string]func(*wakingChat, string) error{
		"delete": func(w *wakingChat, turn string) error {
			return w.svc.CancelQueuedTurn(context.Background(), testSession, turn)
		},
		"stop": (*wakingChat).press,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWakingChat(t)
			turn := w.send("first")
			w.awaitHeld(beforeTheAgentStarts)
			w.changing = func() {
				w.release()
				for range 30 { // Long enough for an agent that does not wait.
					if len(w.agent.sentTexts()) != 0 {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			if err := press(w, turn); err != nil {
				t.Errorf("press: %v", err)
			}
			w.gets()
		})
	}
}

// sleepsAgain stops the agent and has the next message wake the chat with a new one.
func (w *wakingChat) sleepsAgain() {
	w.t.Helper()
	ctx := context.Background()
	if err := w.svc.Stop(ctx, testSession); err != nil {
		w.t.Fatal(err)
	}
	record, _, err := w.st.GetSession(ctx, testSession)
	if err != nil {
		w.t.Fatal(err)
	}
	w.advance(time.Second)
	at, turns := w.now(), w.agent.turnSeq
	if asleep, err := w.st.SetSessionHibernated(ctx, testSession, record.Revision, &at); err != nil || !asleep {
		w.t.Fatalf("mark the chat asleep = %v, %v", asleep, err)
	}
	w.agent = newFakeConversation()
	w.agent.turnSeq = turns
	w.holds = map[string]*wakeHold{beforeTheAgentStarts: newWakeHold(), beforeTheQueueIsSent: newWakeHold()}
}

// Whenever the press comes, a deleted message is never sent, and a stopped one
// is not sent or its turn is stopped. No press is refused. Half the presses come
// around the start of the agent, half around the moment it is sent the queue.
func TestDeleteAndStopNeverLoseARaceWithTheWake(t *testing.T) {
	const rounds = 80
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop %v", stop), func(t *testing.T) {
			w := newWakingChat(t)
			sentFirst := 0
			for round := range rounds {
				if round > 0 {
					w.sleepsAgain()
				}
				agent, interrupted := w.agent, make(chan string, 4)
				agent.onSend = func(turn string) {
					go agent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: turn})
				}
				agent.onInterrupt = func(turn string) { interrupted <- turn }
				turn := w.send("first")
				w.awaitHeld(beforeTheAgentStarts)
				if round%2 == 1 {
					w.goesOnTo(beforeTheQueueIsSent)
				}
				w.release()
				time.Sleep(time.Duration(round/2) * 20 * time.Microsecond)
				var err error
				if stop {
					err = w.press(turn)
				} else {
					err = w.svc.CancelQueuedTurn(context.Background(), testSession, turn)
				}
				if waitErr := w.svc.WaitForWake(context.Background(), testSession); waitErr != nil {
					t.Fatal(waitErr)
				}
				sent := len(agent.sentTexts()) != 0
				if sent {
					sentFirst++
				}
				switch {
				case stop && err != nil:
					t.Fatalf("round %d: stop refused: %v (sent %v)", round, err, sent)
				case stop && sent && len(interrupted) == 0:
					t.Fatalf("round %d: stopped, but the agent works on it", round)
				case !stop && (err == nil) == sent:
					t.Fatalf("round %d: delete = %v, sent %v", round, err, sent)
				}
			}
			t.Logf("the agent got the message first in %d of %d rounds", sentFirst, rounds)
		})
	}
}

// parks queues a notice that waits on purpose: no start is asked for it.
func (w *wakingChat) parks(text string) string {
	w.t.Helper()
	id, err := w.svc.RelaySessionChatTurn(ports.WithParked(context.Background()), testSession, text, "notice-1", ports.MessageDeliveryOptions{})
	if err != nil {
		w.t.Fatalf("park %q: %v", text, err)
	}
	return id
}

func (w *wakingChat) turnIs(turnID string, want domain.TurnState) {
	w.t.Helper()
	if turn, err := w.st.TurnByID(context.Background(), turnID); err != nil || turn.State != want {
		w.t.Errorf("the message is %s, want %s (err %v)", turn.State, want, err)
	}
}

// Nothing is about to send a parked notice while its chat sleeps, nor when the
// chat is only opened: that starts the agent and leaves the queue alone.
func TestAParkedNoticeOfASleepingChatCanBeDeletedButNotStopped(t *testing.T) {
	for _, opened := range []bool{false, true} {
		parked := func(t *testing.T) (*wakingChat, string) {
			w := newWakingChat(t)
			notice := w.parks("CI failed")
			if opened {
				done := make(chan struct{})
				go func() { defer close(done); _ = w.svc.SetChatView(context.Background(), testSession, "view", true) }()
				t.Cleanup(func() { w.release(); <-done })
				w.awaitHeld(beforeTheAgentStarts)
			}
			return w, notice
		}
		for _, named := range []bool{false, true} {
			t.Run(fmt.Sprintf("stop, opened %v, named %v", opened, named), func(t *testing.T) {
				w, notice := parked(t)
				turn := ""
				if named {
					turn = notice
				}
				if err := w.press(turn); !errors.Is(err, chatsvc.ErrNoController) {
					t.Errorf("stop = %v, want %v", err, chatsvc.ErrNoController)
				}
				w.turnIs(notice, domain.TurnStateQueued)
			})
		}
		t.Run(fmt.Sprintf("delete, opened %v", opened), func(t *testing.T) {
			w, notice := parked(t)
			if err := w.svc.CancelQueuedTurn(context.Background(), testSession, notice); err != nil {
				t.Errorf("delete: %v", err)
			}
			w.turnIs(notice, domain.TurnStateCancelled)
		})
	}
}

// A message's wake sends the parked notice too, so a Stop stops both.
func TestAStopWhileAMessageWakesTheChatStopsAParkedNoticeToo(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped %v", stopped), func(t *testing.T) {
			w := newWakingChat(t)
			notice := w.parks("CI failed")
			message := w.send("look at this")
			w.awaitHeld(beforeTheAgentStarts)
			if stopped {
				if err := w.press(""); err != nil {
					t.Fatalf("stop: %v", err)
				}
				w.turnIs(notice, domain.TurnStateInterrupted)
				w.turnIs(message, domain.TurnStateInterrupted)
				w.gets()
				return
			}
			w.release()
			for range 200 {
				if len(w.agent.sentTexts()) > 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			sent := strings.Join(w.agent.sentTexts(), "\n")
			if !strings.Contains(sent, "CI failed") || !strings.Contains(sent, "look at this") {
				t.Errorf("the agent was sent %q, want the notice and the message", sent)
			}
		})
	}
}
