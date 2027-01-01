package chat_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// stuckWindow is a chat where one stuck report has stopped a turn, so that the
// worker's next one waits until the window of the first ends.
type stuckWindow struct {
	*queuedReports
	wakes  *reportWakes
	target domain.SessionID
	opened time.Time
	stops  []string
}

func newStuckWindow(t *testing.T, parentWorker bool) *stuckWindow {
	t.Helper()
	w := &stuckWindow{queuedReports: newQueuedReports(t)}
	if parentWorker {
		w.asWorker()
		w.target = testSession
	}
	w.conv.onInterrupt = func(turn string) { w.stops = append(w.stops, turn) }
	w.wakes = newReportWakes(t, w.st, w.svc)
	w.svc.SetReportCoordinator(w.wakes.reports)
	w.opened = w.now()
	w.wakes.now = w.opened
	w.stuckAt("cannot build", w.target, w.opened)
	w.wakes.retry()
	w.stopped("provider-turn-1")
	w.end("provider-turn-1", ports.ChatEvent{TurnState: domain.TurnStateInterrupted})
	w.started(2)
	return w
}

// end lets the running turn end, a second after what came before.
func (w *stuckWindow) end(turn string, event ports.ChatEvent) {
	w.t.Helper()
	w.advance(time.Second)
	event.Kind, event.ProviderTurnID = ports.ChatEventTurnCompleted, turn
	w.conv.emit(event)
	w.awaitSnapshot(w.t, func(s store.ConversationSnapshot) bool {
		for _, saved := range s.Turns {
			if saved.ProviderTurnID == turn {
				return saved.State == event.TurnState
			}
		}
		return false
	})
	w.advance(time.Second)
}

// started waits for the nth turn sent to the agent, which then runs.
func (w *stuckWindow) started(n int) {
	w.t.Helper()
	w.awaitSnapshot(w.t, func(store.ConversationSnapshot) bool { return len(w.conv.sentMessages()) == n })
	w.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: providerTurn(n)})
}

func (w *stuckWindow) stopped(want ...string) {
	w.t.Helper()
	if len(w.stops) != len(want) || len(want) > 0 && w.stops[len(want)-1] != want[len(want)-1] {
		w.t.Fatalf("stuck reports stopped %q, want %q", w.stops, want)
	}
}

// repeat files a second stuck report, which waits out the window.
func (w *stuckWindow) repeat() {
	w.t.Helper()
	w.advance(time.Second)
	w.stuckAt("no disk space", w.target, w.now())
	w.wakes.now = w.now()
	w.wakes.retry()
	w.owes("no disk space", "")
}

// closeWindow lets the second report be due, and tries it as often as it wants.
func (w *stuckWindow) closeWindow() {
	w.t.Helper()
	w.wakes.now = w.opened.Add(reportsvc.ReportInterruptWindow + time.Second)
	for range 10 {
		w.wakes.retry()
	}
}

// A second stuck report of a worker waits until the first one's window ends. When
// a turn does not complete in that time while a message of the person's is queued,
// the turn they start next is theirs: the report must not stop it, and follows it.
func TestAStuckReportWaitingOutItsWindowDoesNotStopThePersonsNextTurn(t *testing.T) {
	for how, act := range map[string]func(w *stuckWindow, held string){
		"send now": func(w *stuckWindow, held string) {
			if _, err := w.svc.PromoteQueuedTurn(context.Background(), testSession, held); err != nil {
				w.t.Fatal(err)
			}
		},
		"a new message": func(w *stuckWindow, _ string) { w.send("go on") },
		"a new message after deleting it": func(w *stuckWindow, held string) {
			if err := w.svc.CancelQueuedTurn(context.Background(), testSession, held); err != nil {
				w.t.Fatal(err)
			}
			w.advance(time.Second)
			w.send("go on")
		},
	} {
		for to, parentWorker := range map[string]bool{"orchestrator": false, "parent worker": true} {
			for _, state := range []domain.TurnState{domain.TurnStateFailed, domain.TurnStateInterrupted, domain.TurnStateRecovered} {
				t.Run(to+", "+string(state)+", "+how, func(t *testing.T) {
					w := newStuckWindow(t, parentWorker)
					held := w.send("fix the login")
					w.repeat()
					w.end("provider-turn-2", ports.ChatEvent{TurnState: state})
					w.sentCount(2)
					act(w, held)
					w.started(3)

					w.closeWindow()
					w.stopped("provider-turn-1")
					w.end("provider-turn-3", ports.ChatEvent{TurnState: domain.TurnStateCompleted})
					w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return sentTo("no disk space", w.conv) == 1 })
					w.wakes.retry()
					if n := sentTo("no disk space", w.conv); n != 1 || w.wakes.failed != 0 {
						t.Fatalf("the agent got the report %d times, %d batches failed", n, w.wakes.failed)
					}
				})
			}
		}
	}
}

func TestAStuckReportWaitsForThePersonsTurnAfterAUsageLimit(t *testing.T) {
	for name, queue := range map[string]func(w *stuckWindow){
		"typed": func(w *stuckWindow) { w.send("fix the login") },
		"ao send in a terminal": func(w *stuckWindow) {
			w.post("send", "", map[string]any{"message": "[via Sam] go on", "senderName": "Sam", "userAuthored": true})
		},
		"typed and another agent": func(w *stuckWindow) {
			w.send("fix the login")
			w.advance(time.Second)
			automaticSenders["another agent's ao send"](w.queuedReports)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newStuckWindow(t, true)
			queue(w)
			w.repeat()
			w.end("provider-turn-2", ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
			if _, err := w.svc.PromoteQueuedTurn(context.Background(), testSession, w.nextQueued()); err != nil {
				t.Fatal(err)
			}
			w.started(3)
			w.closeWindow()
			w.stopped("provider-turn-1")
			w.got(0, "no disk space")
			w.end("provider-turn-3", ports.ChatEvent{TurnState: domain.TurnStateCompleted})
			w.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return sentTo("no disk space", w.conv) == 1 })
			w.wakes.retry()
			w.got(1, "no disk space")
			if w.wakes.failed != 0 {
				t.Fatalf("%d batches failed", w.wakes.failed)
			}
		})
	}
}

// In every other case the second report stops what runs when its window ends.
func TestAStuckReportWaitingOutItsWindowStillStopsATurn(t *testing.T) {
	for name, next := range map[string]func(w *stuckWindow){
		"nothing was queued behind a failed turn": func(w *stuckWindow) {
			w.repeat()
			w.end("provider-turn-2", ports.ChatEvent{TurnState: domain.TurnStateFailed})
			w.send("go on")
		},
		"the message went after a completed turn": func(w *stuckWindow) {
			w.send("fix the login")
			w.repeat()
			w.end("provider-turn-2", ports.ChatEvent{TurnState: domain.TurnStateCompleted})
		},
		"only another session's message was queued": func(w *stuckWindow) {
			automaticSenders["another agent's ao send"](w.queuedReports)
			w.repeat()
			w.end("provider-turn-2", ports.ChatEvent{TurnState: domain.TurnStateFailed})
			w.send("go on")
		},
		"a person's Stop took the message out": func(w *stuckWindow) {
			w.send("fix the login")
			w.repeat()
			w.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
			w.awaitSnapshot(w.t, func(s store.ConversationSnapshot) bool { return s.Turns[1].State == domain.TurnStateInterrupted })
			w.stops = w.stops[:1]
			w.advance(time.Second)
			w.send("go on")
		},
		"the message waited before the report": func(w *stuckWindow) {
			held := w.send("fix the login")
			w.end("provider-turn-2", ports.ChatEvent{TurnState: domain.TurnStateFailed})
			if _, err := w.svc.PromoteQueuedTurn(context.Background(), testSession, held); err != nil {
				w.t.Fatal(err)
			}
			w.started(3)
			w.repeat()
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newStuckWindow(t, true)
			next(w)
			w.started(3)
			w.closeWindow()
			w.stopped("provider-turn-1", "provider-turn-3")
		})
	}
}
