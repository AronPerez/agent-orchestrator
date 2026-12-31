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
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

var errRefused = refusedError{msg: "not now"}

// startWakes has due reports sent into the chat from here on.
func (q *queuedReports) startWakes() *reportWakes {
	q.t.Helper()
	wakes := newReportWakes(q.t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	return wakes
}

// awaitBack waits until no message carries the report any more.
func (q *queuedReports) awaitBack(note string) {
	q.t.Helper()
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool {
		got, found, err := q.st.GetReport(context.Background(), note)
		return err == nil && found && got.DeliveryState == domain.ReportPending && got.DeliveredTurnID == ""
	})
}

// staysHeld gives reports days to start something. They must not, and the chat
// keeps showing this many failed messages.
func (q *queuedReports) staysHeld(failed int, notes ...string) {
	q.t.Helper()
	sent := len(q.conv.sentMessages())
	wakes := q.startWakes()
	for range 5 {
		wakes.retry()
		wakes.now = wakes.now.Add(12 * time.Hour)
	}
	q.sentCount(sent)
	for _, note := range notes {
		q.owes(note, "")
	}
	snapshot, err := q.st.LoadConversationSnapshot(context.Background(), q.ctrl.ConversationID())
	if err != nil {
		q.t.Fatal(err)
	}
	got := 0
	for _, turn := range snapshot.Turns {
		if turn.State == domain.TurnStateFailed {
			got++
		}
	}
	if got != failed || wakes.failed != 0 {
		q.t.Fatalf("the chat shows %d failed messages and %d batches counted as failed, want %d and none", got, wakes.failed, failed)
	}
	q.startWakes() // The next message is sent today, not days from now.
}

// atWork waits until the agent is past the turn ended and nothing is left on its
// way to it, and returns the turn it is at now, or "" when the chat is idle.
func (q *queuedReports) atWork(ended string) string {
	q.t.Helper()
	var running string
	q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool {
		running = ""
		queued := false
		for _, turn := range s.Turns {
			switch turn.State {
			case domain.TurnStateQueued:
				queued = true
			case domain.TurnStateRunning:
				running = turn.ProviderTurnID
				if running == "" || running == ended {
					return false
				}
			}
		}
		return running != "" || !queued
	})
	return running
}

// comesOnce lets the agent finish what it gets, with everything due, and checks
// that it was told note once in all of its conversations.
func (q *queuedReports) comesOnce(note string, turns []string, before ...*fakeConversation) {
	q.t.Helper()
	wakes := q.startWakes()
	for _, turn := range turns {
		wakes.now = wakes.now.Add(time.Hour)
		wakes.retry()
		switch running := q.atWork(""); running {
		case turn:
			q.finishTurn(turn, 1)
			q.atWork(turn)
		case "": // It got everything in fewer turns.
		default:
			q.t.Fatalf("the agent is at %s, want %s", running, turn)
		}
	}
	time.Sleep(20 * time.Millisecond) // A second copy would come by now.
	if got := sentTo(note, append(before, q.conv)...); got != 1 {
		q.t.Fatalf("the agent got %q %d times, want once: %q", note, got, q.conv.sentTexts())
	}
}

// nextMessages are what can reach a chat after a message of its failed.
var nextMessages = map[string]func(q *queuedReports){
	"a typed message": func(q *queuedReports) { q.send("go on") },
	"another report": func(q *queuedReports) {
		q.report("ready to merge")
		wakes := q.startWakes()
		wakes.now = wakes.now.Add(time.Minute)
		wakes.retry()
	},
	"a timer": func(q *queuedReports) {
		if err := q.startWakes().reports.DeliverEvent(context.Background(), testProject, "a routine is due", "event-1"); err != nil {
			q.t.Fatal(err)
		}
	},
}

// The agent can refuse a queued message when its turn comes. The worker report in
// it starts nothing by itself, however long that is, and goes with the next message.
func TestAReportTheAgentRefusedGoesWithTheNextMessage(t *testing.T) {
	for carrier, send := range carriers {
		for place, ahead := range map[string][]string{"": nil, " behind another message": {"ahead of it"}} {
			for next, bring := range nextMessages {
				t.Run(carrier+place+", then "+next, func(t *testing.T) {
					q := newQueuedReports(t)
					for _, text := range ahead {
						q.send(text)
					}
					q.report("tests pass")
					if err := send(q, q.startWakes()); err != nil {
						t.Fatal(err)
					}
					refused := q.reportTurn("tests pass")
					q.refuseSends(errRefused)
					q.endRunningTurn(domain.TurnStateCompleted)
					q.awaitFailed(refused)
					q.awaitBack("tests pass")
					q.refuseSends(nil)
					q.staysHeld(len(ahead)+1, "tests pass")

					bring(q)
					q.reportTurn("tests pass")
					q.comesOnce("tests pass", []string{"provider-turn-2", "provider-turn-3"})
				})
			}
		}
	}
}

// The next message can be refused as well. The report waits again, and the chat
// shows one more failed message, for that one.
func TestAReportRefusedTwiceWaitsAgain(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first try")
	q.refuseSends(errRefused)
	q.endRunningTurn(domain.TurnStateCompleted)
	q.awaitFailed(first)
	q.awaitBack("tests pass")
	q.refuseSends(nil)

	if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
		t.Fatal(err)
	}
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	second := q.send("second try")
	q.owes("tests pass", second)
	q.refuseSends(errRefused)
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
	q.awaitFailed(second)
	q.awaitBack("tests pass")
	q.refuseSends(nil)
	q.staysHeld(2, "tests pass")

	q.send("go on")
	q.comesOnce("tests pass", []string{"provider-turn-3", "provider-turn-4"})
}

// When the connection drops during a send, nobody knows whether the agent has the
// message. It is shown as failed, and its report is not sent again by itself.
func TestAReportWhoseSendMayHaveArrivedStaysWithItsMessage(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			if err := send(q, q.startWakes()); err != nil {
				t.Fatal(err)
			}
			failed := q.reportTurn("tests pass")
			q.refuseSends(errors.New("connection reset"))
			q.endRunningTurn(domain.TurnStateCompleted)
			q.awaitFailed(failed)
			q.refuseSends(nil)
			q.staysHeld(1)
			q.send("go on")
			q.sentCount(2)
			q.owes("tests pass", failed)
			if got := sentTo("tests pass", q.conv); got != 0 {
				t.Fatalf("the agent got the report %d times", got)
			}
		})
	}
}

// Retry sends a failed message as it was, so it is refused for one that gave its
// report back: the next message has brought it by then.
func TestRetryDoesNotBringARefusedReportASecondTime(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	refused := q.send("first try")
	q.refuseSends(errRefused)
	q.endRunningTurn(domain.TurnStateCompleted)
	q.awaitFailed(refused)
	q.awaitBack("tests pass")
	q.refuseSends(nil)

	q.send("go on")
	q.finishTurn("provider-turn-2", 2)
	q.atWork("provider-turn-2")
	if _, err := q.svc.RetryTurn(context.Background(), testSession, refused); !errors.Is(err, chatsvc.ErrRetryDeliveryUncertain) {
		t.Fatalf("retry = %v, want %v", err, chatsvc.ErrRetryDeliveryUncertain)
	}
	q.comesOnce("tests pass", []string{"provider-turn-3", "provider-turn-4"})
}

// An agent can take a message and then fail to start on it. Retry is there for
// that one, and brings the report, so no other message does.
func TestARetriedMessageBringsItsReportItself(t *testing.T) {
	agent := newFakeConversation()
	var broken bool
	var started []string
	h := newHarnessWithConversation(t, &deferredConversation{fakeConversation: agent, start: func(string) error {
		if broken {
			return errors.New("the agent did not start")
		}
		sent := agent.sentTexts()
		started = append(started, sent[len(sent)-1])
		return nil
	}})
	h.conv = agent
	q := queueReportsOn(t, h)
	q.report("tests pass")
	failed := q.send("first try")
	broken = true
	q.endRunningTurn(domain.TurnStateCompleted)
	q.awaitFailed(failed)
	broken = false
	q.staysHeld(1)
	q.owes("tests pass", failed)

	q.send("go on")
	q.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-3"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-3", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return s.Turns[len(s.Turns)-1].State == domain.TurnStateCompleted
	})
	if _, err := q.svc.RetryTurn(context.Background(), testSession, failed); err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, text := range started {
		got += strings.Count(text, "tests pass")
	}
	if got != 1 {
		t.Fatalf("the agent started with the report %d times: %q", got, started)
	}
}

// A queued message can also fail before the agent is asked. Its report waits for
// the next message in the same way.
func TestAReportInAMessageThatFailsUnsentGoesWithTheNextMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		fail   func(t *testing.T) *queuedNotes
		failed int
	}{
		"its agent cannot start": {func(t *testing.T) *queuedNotes { return failQueuedSwitch(t, nil, "tests pass") }, 1},
		"the chat cannot wake":   {func(t *testing.T) *queuedNotes { return failWake(t, "tests pass") }, 1},
		// The turn it waited behind failed as well.
		"it can no longer be read": {func(t *testing.T) *queuedNotes { return sendInvalidNow(t, "tests pass") }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			n := tc.fail(t)
			n.staysHeld(tc.failed, "tests pass")
			next := n.send("go on")
			n.owes("tests pass", next)
		})
	}
}

// A chat that cannot wake fails everything that waits in it. No report may bring
// one more failed message, not even while others still wait behind its own.
func TestAChatThatCannotWakeAddsNoFailedMessages(t *testing.T) {
	ctx := context.Background()
	h, before := hibernationHarnessWith(t, "", func(*chatsvc.Options) {})
	makeOrchestrator(t, h)
	q := queueReportsOn(t, h)
	q.endRunningTurn(domain.TurnStateCompleted)
	wakeOnNewRelease(t, h, before, ports.ErrChatAuthRequired)
	if err := q.svc.DrainQueued(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	if stopped, err := q.svc.RestartForNewPrompt(ctx, testSession); err != nil || !stopped {
		t.Fatalf("restart for a new prompt = %v, %v", stopped, err)
	}
	if err := q.svc.WaitForWake(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	q.svc.SetWakeCallback(func(context.Context, domain.SessionID) error { <-hold; return ports.ErrChatAuthRequired })
	q.report("tests pass")
	first := q.send("first")
	second := q.send("second")
	due := 0
	q.st.OnMessagesUndelivered(func(domain.SessionID, time.Time) { due++ })
	close(hold)
	q.awaitFailed(first)
	q.awaitFailed(second)
	if err := q.svc.WaitForWake(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	q.awaitBack("tests pass")
	q.staysHeld(2, "tests pass")
	if due != 0 {
		t.Fatalf("the report was due %d times while the chat could not wake", due)
	}
}

// Sending now takes the queue along. When the agent refuses that, the reports in
// it wait for the next message too.
func TestReportsTakenAlongByARefusedSendNowWait(t *testing.T) {
	h, provider := steerHarness(t)
	q := queueReportsOn(t, h)
	q.conv = provider.fakeConversation
	q.report("tests pass")
	queued := q.send("first try")
	provider.failWith(ports.ErrChatNoSteerableTurn)
	q.refuseSends(errRefused)
	if _, err := q.svc.SteerOrSend(context.Background(), testSession, ports.ChatUserMessage{
		Text: "now", ClientMessageID: "now", Origin: domain.MessageOriginHuman,
	}, false); err == nil {
		t.Fatal("the agent took the message")
	}
	q.refuseSends(nil)
	q.awaitFailed(queued)
	q.staysHeld(3, "tests pass") // This chat had one more message waiting.
	q.owes("tests pass", q.send("go on"))
}

// The refusal can come before the report is saved as delivered in that message.
func TestAReportRefusedWhileItsMessageIsAcceptedWaits(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			q := newQueuedReports(t)
			q.report("tests pass")
			st := &atAccept{Store: q.st}
			wakes := newReportWakes(t, st, q.svc)
			q.svc.SetReportCoordinator(wakes.reports)
			st.between = func() {
				queued := q.nextQueued()
				q.refuseSends(errRefused)
				q.endRunningTurn(domain.TurnStateCompleted)
				q.awaitFailed(queued)
				time.Sleep(quietWait) // The report comes back right after that.
				q.refuseSends(nil)
			}
			if err := send(q, wakes); err != nil {
				t.Fatal(err)
			}
			q.staysHeld(1, "tests pass")
			q.send("go on")
			q.comesOnce("tests pass", []string{"provider-turn-2", "provider-turn-3"})
		})
	}
}

// A worker's own messages take no reports along, so what its workers reported
// follows the next one. The results of its subagents, which still run, come too.
func TestInAWorkersChatARefusedReportFollowsTheNextMessage(t *testing.T) {
	for name, subagent := range map[string]bool{"of a worker it started": false, "of its subagent": true} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			q.asWorker()
			if subagent {
				q.subagent()
			}
			q.reportTo("tests pass", testSession)
			q.startWakes().retry()
			refused := q.reportTurn("tests pass")
			q.refuseSends(errRefused)
			q.endRunningTurn(domain.TurnStateCompleted)
			q.awaitFailed(refused)
			q.awaitBack("tests pass")
			q.refuseSends(nil)
			q.staysHeld(1, "tests pass")

			q.send("go on")
			q.comesOnce("tests pass", []string{"provider-turn-2", "provider-turn-3"})
		})
	}
}

// The service can stop after it took messages from the queue and before it asked
// the agent. No agent refused them, so their reports come again by themselves, as
// those of messages that only waited do.
func TestAReportTakenButNotSentAtARestartComesByItself(t *testing.T) {
	for carrier, send := range carriers {
		for place, ahead := range map[string][]string{"": nil, " behind another message": {"ahead of it"}} {
			for name, kept := range map[string]bool{"the agent kept running": true, "the agent is gone": false} {
				t.Run(carrier+place+", "+name, func(t *testing.T) {
					ctx := context.Background()
					q := queueReportsOn(t, chatWithALastingAgent(t))
					for _, text := range ahead {
						q.send(text)
					}
					q.report("tests pass")
					if err := send(q, q.startWakes()); err != nil {
						t.Fatal(err)
					}
					conversation, err := q.st.ConversationForSession(ctx, testSession)
					if err != nil {
						t.Fatal(err)
					}
					if batch, err := q.st.ClaimQueuedBatch(ctx, conversation.ID, true, 0, q.now()); err != nil || len(batch) != len(ahead)+1 {
						t.Fatalf("took %d messages, %v", len(batch), err)
					}

					before := q.conv
					h, agent := q.restartKeepingAgent(t)
					h.conv, q.harness = agent, h
					if !kept {
						if err := q.st.SettleOrphanedTurns(ctx, testSession, "", time.Now().UTC()); err != nil {
							t.Fatal(err)
						}
					}
					q.owes("tests pass", "")
					wakes := q.startWakes()
					wakes.now = wakes.now.Add(time.Hour)
					wakes.retry()
					q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
					q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 1 })
					q.comesOnce("tests pass", []string{"provider-turn-11", "provider-turn-12"}, before)
				})
			}
		}
	}
}

// A refusal is saved together with the report it gives back, so a restart right
// after it loses nothing.
func TestAReportRefusedRightBeforeARestartGoesWithTheNextMessage(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			ctx := context.Background()
			q := queueReportsOn(t, chatWithALastingAgent(t))
			q.report("tests pass")
			if err := send(q, q.startWakes()); err != nil {
				t.Fatal(err)
			}
			turnID := q.reportTurn("tests pass")
			conversation, err := q.st.ConversationForSession(ctx, testSession)
			if err != nil {
				t.Fatal(err)
			}
			if batch, err := q.st.ClaimQueuedBatch(ctx, conversation.ID, true, 0, q.now()); err != nil || len(batch) != 1 {
				t.Fatalf("took %d messages, %v", len(batch), err)
			}
			if err := q.st.MarkTurnProviderDeliveryAttempted(ctx, turnID); err != nil {
				t.Fatal(err)
			}
			if _, err := q.st.FailRefusedBatch(ctx, turnID, "not now", nil, "", []string{turnID}, q.now()); err != nil {
				t.Fatal(err)
			}

			before := q.conv
			h, agent := q.restartKeepingAgent(t)
			h.conv, q.harness = agent, h
			if err := q.st.SettleOrphanedTurns(ctx, testSession, "", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			q.owes("tests pass", "")
			q.startWakes()
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
			q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State.Terminal() })
			q.send("go on")
			q.comesOnce("tests pass", []string{"provider-turn-11"}, before)
		})
	}
}

func TestIdleRefusalHoldsReportUntilNextMessage(t *testing.T) {
	for carrier, send := range carriers {
		t.Run(carrier, func(t *testing.T) {
			q := newQueuedReports(t)
			q.endRunningTurn(domain.TurnStateCompleted)
			q.report("tests pass")
			q.refuseSends(errRefused)
			err := send(q, q.startWakes())
			if carrier == "with a typed message" && !errors.Is(err, errRefused) {
				t.Fatalf("typed send = %v, want refusal", err)
			}
			q.refuseSends(nil)
			q.staysHeld(1, "tests pass")
			q.owes("tests pass", q.send("go on"))
			q.comesOnce("tests pass", []string{"provider-turn-2"})
			q.got(0, "and then this")
		})
	}
}

func TestIdleRefusalLeavesOneFailedTimer(t *testing.T) {
	q := newQueuedReports(t)
	wakes := q.startWakes()
	ctx := context.Background()
	if err := wakes.reports.DeliverEvent(ctx, testProject, "build ended", "event-1"); err != nil {
		t.Fatal(err)
	}
	q.failRunningTurn()
	q.report("tests pass")
	timer := &buildTimer{}
	wakes.reports.SetEventSource(timer)
	q.refuseSends(errRefused)
	if err := wakes.reports.DeliverEvent(ctx, testProject, "routine due", "event-2"); err != nil {
		t.Fatal(err)
	}
	if !timer.fired {
		t.Fatal("the timer would fire again")
	}
	q.refuseSends(nil)
	q.staysHeld(3, "tests pass")
	q.send("go on")
	q.comesOnce("tests pass", []string{"provider-turn-2"})
	q.got(0, timerText)
}

func TestFailedTurnKeepsAcceptedReport(t *testing.T) {
	q := newQueuedReports(t)
	q.endRunningTurn(domain.TurnStateCompleted)
	q.report("tests pass")
	q.startWakes().retry()
	turnID := q.reportTurn("tests pass")
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateFailed})
	q.awaitFailed(turnID)
	q.send("go on")
	q.owes("tests pass", turnID)
	q.comesOnce("tests pass", []string{"provider-turn-3"})
}

func TestIdleRefusalWithoutReportsKeepsTheError(t *testing.T) {
	q := newQueuedReports(t)
	q.endRunningTurn(domain.TurnStateCompleted)
	wakes := q.startWakes()
	q.refuseSends(errRefused)
	ctx := context.Background()
	if err := wakes.reports.DeliverEvent(ctx, testProject, "timer due", "timer"); !errors.Is(err, errRefused) {
		t.Fatalf("bare timer = %v, want refusal", err)
	}
	if _, err := q.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go on", Origin: domain.MessageOriginHuman}); !errors.Is(err, errRefused) {
		t.Fatalf("typed send = %v, want refusal", err)
	}
	if _, err := q.svc.RelayChatTurnWithID(ports.WithReportClaim(ctx, "expired"), testSession, "stale wake", "old"); !errors.Is(err, errRefused) {
		t.Fatalf("stale claim = %v, want refusal", err)
	}
	drop := errors.New("connection reset")
	q.refuseSends(drop)
	if _, err := q.svc.RelayChatTurnWithID(ports.WithReportClaim(ctx, "expired"), testSession, "lost wake", "lost"); !errors.Is(err, drop) {
		t.Fatalf("stale claim on dropped send = %v, want connection error", err)
	}
}

func TestRefusedWakeCannotUseAnotherQueuedTurnsReport(t *testing.T) {
	ctx := context.Background()
	q := newQueuedReports(t)
	w := q.startWakes()
	q.report("prior report")
	if err := w.reports.DeliverEvent(ctx, testProject, "earlier", "earlier-key"); err != nil {
		t.Fatal(err)
	}
	prior := q.reportTurn("prior report")
	q.failRunningTurn()
	q.refuseSends(errRefused)
	_, err := q.svc.RelayChatTurnWithID(ports.WithReportClaim(ctx, "expired"), testSession, "stale wake", "old")
	if !errors.Is(err, errRefused) {
		t.Errorf("stale wake returned %v, want refusal", err)
	}
	q.awaitFailed(prior)
	q.awaitBack("prior report")
	q.refuseSends(nil)
	q.staysHeld(3, "prior report")
	q.send("go on")
	q.comesOnce("prior report", []string{"provider-turn-2"})
}
