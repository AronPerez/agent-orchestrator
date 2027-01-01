package chat_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// A stopWindow is a chat whose running turn the person stops, and a report that
// comes due around the press, before the agent has ended the turn.
type stopWindow struct {
	*queuedReports
	wakes  *reportWakes
	target domain.SessionID
}

func newStopWindow(t *testing.T, h *harness, parentWorker bool) *stopWindow {
	t.Helper()
	w := &stopWindow{queuedReports: queueReportsOn(t, h)}
	if parentWorker {
		w.asWorker()
		w.target = testSession
	}
	w.wakes = w.startWakes()
	return w
}

// comesDue files a report that is due and has it sent into the chat.
func (w *stopWindow) comesDue(note string) string {
	w.t.Helper()
	w.reportTo(note, w.target)
	w.wakes.now = time.Now().UTC().Add(time.Second)
	w.wakes.retry()
	return w.reportTurn(note)
}

func (w *stopWindow) press(by domain.QueueStop) error {
	return w.svc.Interrupt(ports.WithQueueStop(context.Background(), by), testSession)
}

// endsTurn has the agent end the turn it was told to stop.
func (w *stopWindow) endsTurn(turn string, state domain.TurnState) {
	w.t.Helper()
	w.advance(time.Second)
	w.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: turn, TurnState: state})
	w.awaitSnapshot(w.t, func(s store.ConversationSnapshot) bool {
		for _, saved := range s.Turns {
			if saved.ProviderTurnID == turn {
				return saved.State == state
			}
		}
		return false
	})
}

// A report starts nothing after the person's Stop, whether it was waiting at the
// press or came due before the turn had ended. Their next message brings it once.
func TestAReportDueAroundStopStartsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		before bool
		after  time.Duration
		ends   domain.TurnState
	}{
		"just before the press": {before: true, ends: domain.TurnStateInterrupted},
		"just after the press":  {after: time.Millisecond, ends: domain.TurnStateInterrupted},
		"long after the press":  {after: time.Minute, ends: domain.TurnStateInterrupted},
		"the turn completes":    {after: time.Second, ends: domain.TurnStateCompleted},
	} {
		for _, parentWorker := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, worker's chat %v", name, parentWorker), func(t *testing.T) {
				w := newStopWindow(t, newHarness(t), parentWorker)
				var queued string
				if tc.before {
					queued = w.comesDue("cannot-build")
				}
				if err := w.press(domain.QueueStoppedByPerson); err != nil {
					t.Fatal(err)
				}
				if !tc.before {
					w.advance(tc.after)
					queued = w.comesDue("cannot-build")
				}
				w.endsTurn("provider-turn-1", tc.ends)
				w.awaitClosed(queued)
				w.wakes.forDays()
				w.sentCount(1)
				w.owes("cannot-build", "")

				w.wakes = w.startWakes()
				w.send("go on")
				w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 2 })
				w.wakes.retry()
				sent := 2
				if parentWorker { // A worker's messages take no reports along: it follows.
					sent = 3
				}
				w.finishTurn("provider-turn-2", sent)
				w.finishTurn("provider-turn-3", sent)
				w.wakes.forDays()
				w.sentCount(sent)
				w.got(1, "cannot-build")
			})
		}
	}
}

// The person's own messages keep today's rule: Stop takes back what was typed
// before it and spares what came after, which then brings the report.
func TestAReportDueWhileStopEndsTheTurnGoesWithATypedMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		before, first, last string // typed before the press, before the report and after it
	}{
		"typed before the press":  {before: "fix the login"},
		"typed before the report": {first: "fix the login"},
		"typed after the report":  {last: "fix the login"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newStopWindow(t, newHarness(t), true)
			typed := func(text string) {
				if text != "" {
					w.send(text)
					w.advance(time.Second)
				}
			}
			typed(tc.before)
			if err := w.press(domain.QueueStoppedByPerson); err != nil {
				t.Fatal(err)
			}
			w.advance(time.Second)
			typed(tc.first)
			w.comesDue("cannot-build")
			typed(tc.last)
			w.endsTurn("provider-turn-1", domain.TurnStateInterrupted)
			if tc.before != "" {
				w.awaitBack("cannot-build")
				w.wakes.forDays()
				w.sentCount(1)
				w.owes("cannot-build", "")
				return
			}
			w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 2 })
			got := w.conv.sentTexts()[1]
			if domain.TypedText(got) != "fix the login" || strings.Count(got, "cannot-build") != 1 {
				t.Fatalf("the agent is sent %q", got)
			}
			w.finishTurn("provider-turn-2", 2)
			w.wakes.forDays()
			w.sentCount(2)
			w.got(1, "cannot-build")
		})
	}
}

// Nothing was stopped when the agent refuses, and nobody may come after a stop that
// no person pressed. The report goes out when the turn ends.
func TestAReportDueDuringAStopThatDoesNotHoldItIsSent(t *testing.T) {
	refuses := errors.New("the agent does not answer")
	for name, tc := range map[string]struct {
		by  domain.QueueStop
		err error
	}{
		"Stop fails":             {by: domain.QueueStoppedByPerson, err: refuses},
		"another session's stop": {by: domain.QueueStoppedBySession},
	} {
		for _, before := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, due before it %v", name, before), func(t *testing.T) {
				provider := &lateCompletionConversation{newFakeConversation(), tc.err}
				h := newHarnessWithConversation(t, provider)
				h.conv = provider.fakeConversation
				w := newStopWindow(t, h, true)
				if before {
					w.comesDue("cannot-build")
				}
				if err := w.press(tc.by); !errors.Is(err, tc.err) {
					t.Fatalf("stop = %v, want %v", err, tc.err)
				}
				w.advance(time.Second)
				if !before {
					w.comesDue("cannot-build")
				}
				w.endsTurn("provider-turn-1", domain.TurnStateCompleted)
				if before && tc.err == nil {
					w.awaitBack("cannot-build") // The Stop is applied after the turn's end is saved.
				}
				w.wakes.now = w.wakes.now.Add(time.Hour)
				w.wakes.retry()
				w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 2 })
				w.finishTurn("provider-turn-2", 2)
				w.wakes.forDays()
				w.sentCount(2)
				w.got(1, "cannot-build")
			})
		}
	}
}

// A timer wakes the orchestrator after a Stop anyway. Taking its message back would
// lose it, so it goes out with the report it carries.
func TestATimerDueWhileStopEndsTheTurnBringsTheReport(t *testing.T) {
	w := newStopWindow(t, newHarness(t), false)
	w.wakes.reports.SetEventSource(&buildTimer{})
	if err := w.press(domain.QueueStoppedByPerson); err != nil {
		t.Fatal(err)
	}
	w.advance(time.Second)
	w.comesDue("cannot-build")
	w.endsTurn("provider-turn-1", domain.TurnStateInterrupted)
	w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 2 })
	w.finishTurn("provider-turn-2", 2)
	w.wakes.forDays()
	w.got(1, "cannot-build")
	w.got(1, timerText)
}

// A service that starts again no longer knows of the Stop. A report that came due
// after the press is then treated like one that was waiting at it: neither is lost.
func TestAReportDueAroundStopSurvivesARestart(t *testing.T) {
	for _, before := range []bool{true, false} {
		for _, ends := range []domain.TurnState{domain.TurnStateInterrupted, domain.TurnStateCompleted} {
			for _, kept := range []bool{true, false} {
				t.Run(fmt.Sprintf("due before the press %v, turn %s, agent kept running %v", before, ends, kept), func(t *testing.T) {
					w := newStopWindow(t, chatWithALastingAgent(t), true)
					if before {
						w.comesDue("cannot-build")
					}
					if err := w.press(domain.QueueStoppedByPerson); err != nil {
						t.Fatal(err)
					}
					w.advance(time.Second)
					if !before {
						w.comesDue("cannot-build")
					}
					old := w.conv
					agent := w.restarted(kept)
					w.wakes = w.startWakes()
					w.advance(time.Second)
					agent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: ends})
					alone := 1 // sent by itself
					if ends == domain.TurnStateInterrupted && kept {
						alone = 0
					}
					w.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
						w.wakes.forDays()
						return len(agent.sentMessages()) >= alone
					})
					time.Sleep(50 * time.Millisecond)
					if got := len(agent.sentMessages()); got != alone {
						t.Fatalf("the agent got %d messages by itself after the restart, want %d: %q", got, alone, agent.sentTexts())
					}
					w.wakes = w.startWakes()
					w.send("go on")
					w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(agent.sentMessages()) >= 1 })
					w.wakes.retry()
					for _, turn := range []string{"provider-turn-11", "provider-turn-12", "provider-turn-13"} {
						w.finishTurn(turn, 1)
						time.Sleep(20 * time.Millisecond)
						w.wakes.now = w.wakes.now.Add(time.Hour)
						w.wakes.retry()
					}
					w.got(1, "cannot-build", old, agent)
				})
			}
		}
	}
}

// One Stop is the person's and one is another session's, for the same turn. The
// person's counts for both, whichever came first.
func TestAReportDueAroundStopWaitsWhenAnotherSessionStopsTheTurnToo(t *testing.T) {
	person, session := domain.QueueStoppedByPerson, domain.QueueStoppedBySession
	for name, stops := range map[string][2]domain.QueueStop{
		"the person first": {person, session}, "the person last": {session, person},
	} {
		for due := range 3 { // before the stops, between them, after them
			t.Run(fmt.Sprintf("%s, due after %d stops", name, due), func(t *testing.T) {
				w := newStopWindow(t, newHarness(t), true)
				var queued string
				for i := range 3 {
					if i == due {
						queued = w.comesDue("cannot-build")
						w.advance(time.Second)
					}
					if i < len(stops) {
						if err := w.press(stops[i]); err != nil {
							t.Fatal(err)
						}
						w.advance(time.Second)
					}
				}
				w.endsTurn("provider-turn-1", domain.TurnStateInterrupted)
				w.awaitClosed(queued)
				w.wakes.forDays()
				w.sentCount(1)
				w.owes("cannot-build", "")
			})
		}
	}
}

// The person stops the next turn too, while the report of the first Stop still
// waits and another comes due. Their next message brings both, once.
func TestAReportDueAroundStopIsToldOnceAfterASecondStop(t *testing.T) {
	w := newStopWindow(t, newHarness(t), false)
	stop := func(turn, note string) {
		if err := w.press(domain.QueueStoppedByPerson); err != nil {
			t.Fatal(err)
		}
		w.advance(time.Second)
		queued := w.comesDue(note)
		w.endsTurn(turn, domain.TurnStateInterrupted)
		w.awaitClosed(queued)
		w.owes(note, "")
	}
	stop("provider-turn-1", "cannot-build")
	if _, err := w.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
		t.Fatal(err)
	}
	w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 2 })
	w.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	stop("provider-turn-2", "tests-pass")
	w.wakes.forDays()
	w.sentCount(2)
	w.owes("cannot-build", "")
	w.owes("tests-pass", "")

	w.wakes = w.startWakes()
	w.send("go on")
	w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 3 })
	w.finishTurn("provider-turn-3", 3)
	w.wakes.forDays()
	w.sentCount(3)
	w.got(1, "cannot-build")
	w.got(1, "tests-pass")
}

// laterStore queues what comes after the press a second later. The clock of a chat
// that can switch agents stands still in these tests.
type laterStore struct {
	*store.Store
	pressed *atomic.Bool
}

func (s laterStore) AppendUserMessage(ctx context.Context, conversationID string, session domain.SessionID, generation string, msg domain.ConversationMessage, turnID string, now time.Time) (bool, error) {
	if s.pressed.Load() {
		now = now.Add(time.Second)
	}
	return s.Store.AppendUserMessage(ctx, conversationID, session, generation, msg, turnID, now)
}

// Stop keeps a message for another agent and what waits behind it. A late report
// starts nothing on the stopped agent; it goes to the other one with that message.
func TestAReportDueAroundStopGoesToTheAgentAQueuedMessageSwitchesTo(t *testing.T) {
	for name, order := range map[string][]string{
		"report, switch, Stop": {"report", "switch", "stop"},
		"switch, report, Stop": {"switch", "report", "stop"},
		"switch, Stop, report": {"switch", "stop", "report"},
		"Stop, report, switch": {"stop", "report", "switch"},
		"Stop, switch, report": {"stop", "switch", "report"},
	} {
		t.Run(name, func(t *testing.T) {
			var pressed atomic.Bool
			h, _, driver := newEditHarnessWithStore(t, false, func(st *store.Store) chatsvc.Store { return laterStore{st, &pressed} })
			w := newStopWindow(t, h, true)
			snapshot := w.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				return len(s.Turns) == 1 && s.Turns[0].State == domain.TurnStateRunning
			})
			ctx := ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson)
			var goesWith string // a report behind the switch keeps its own message
			for _, step := range order {
				switch step {
				case "report":
					goesWith = w.comesDue("cannot-build")
				case "stop":
					if err := w.svc.InterruptTurn(ctx, testSession, snapshot.Turns[0].ID); err != nil {
						t.Fatal(err)
					}
					pressed.Store(true)
				case "switch":
					turn, switched, err := switchAndSend(context.Background(), h, testSession,
						domain.ProviderSwitchRequest{TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "other-agent", QueueWhenBusy: true},
						ports.ChatUserMessage{Text: "over to you", ClientMessageID: "other", Origin: domain.MessageOriginHuman})
					if err != nil || switched || turn.State != domain.TurnStateQueued {
						t.Fatalf("queued switch = %+v, switched %v, %v", turn, switched, err)
					}
					goesWith = turn.ID
				}
			}
			driver.mu.Lock()
			other := driver.fresh
			driver.mu.Unlock()
			w.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
			w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return sentTo("cannot-build", other) > 0 })
			w.wakes.forDays()
			w.sentCount(1)
			w.got(1, "over to you", other)
			w.got(1, "cannot-build", other)
			w.owes("cannot-build", goesWith)
		})
	}
}

// Stop ends the subagents, so a late result of theirs goes nowhere, as one that
// was waiting at the press. A worker's report in the same wake is kept.
func TestAReportDueAroundStopIsKeptWithoutASubagentsResult(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprintf("due before the press %v", before), func(t *testing.T) {
			w := newStopWindow(t, newHarness(t), true)
			comeDue := func() string {
				w.reportTo("cannot-build", w.target)
				w.subagent()
				queued := w.comesDue("subagent-result")
				w.owes("cannot-build", queued)
				return queued
			}
			var queued string
			if before {
				queued = comeDue()
			}
			if err := w.press(domain.QueueStoppedByPerson); err != nil {
				t.Fatal(err)
			}
			w.advance(time.Second)
			if !before {
				queued = comeDue()
			}
			w.endsTurn("provider-turn-1", domain.TurnStateInterrupted)
			w.awaitClosed(queued)
			w.wakes.forDays()
			w.sentCount(1)
			w.owes("cannot-build", "")
			w.owes("subagent-result", queued)

			w.wakes = w.startWakes()
			w.send("go on")
			w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == 2 })
			w.wakes.retry()
			w.finishTurn("provider-turn-2", 3)
			w.finishTurn("provider-turn-3", 3)
			w.wakes.forDays()
			w.sentCount(3)
			w.got(1, "cannot-build")
			w.got(0, "subagent-result")
		})
	}
}
