package chat_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// stoppedReport leaves a report waiting after the person's Stop, in the project's
// orchestrator chat or in the chat of the worker that started the reporter.
func stoppedReport(t *testing.T, h *harness, parentWorker bool) (*queuedReports, *reportWakes) {
	t.Helper()
	return stoppedReportWith(t, h, parentWorker, func(*queuedReports) {})
}

// stoppedReportWith runs during after the person pressed Stop and before the
// agent has ended its turn.
func stoppedReportWith(t *testing.T, h *harness, parentWorker bool, during func(q *queuedReports)) (*queuedReports, *reportWakes) {
	t.Helper()
	q := queueReportsOn(t, h)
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
	q.stopRunning(func() { during(q) })
	q.awaitClosed(queued)
	q.owes("cannot build", "")
	return q, wakes
}

func (w *reportWakes) forDays() {
	w.t.Helper()
	for range 5 {
		w.retry()
		w.now = w.now.Add(12 * time.Hour)
	}
}

// What a person sends from a plain terminal or with a note button is stored as
// automation, and brings the report a Stop left waiting as a typed message does.
func TestAPersonsRelayedMessageBringsTheStoppedReport(t *testing.T) {
	for name, send := range map[string]func(q *queuedReports){
		"ao send in a terminal": func(q *queuedReports) {
			q.post("send", "", map[string]any{"message": "[via Sam] go on", "senderName": "Sam", "userAuthored": true})
		},
		"ao send --steer in a terminal": func(q *queuedReports) {
			q.post("conversation/steer-or-send", "", map[string]any{"text": "[via Sam] go on", "senderName": "Sam", "clientMessageId": "steer-1"})
		},
		"a note button": func(q *queuedReports) {
			q.post("send", "", map[string]any{"message": "go on", "userAuthored": true})
		},
	} {
		for _, parentWorker := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, worker's chat %v", name, parentWorker), func(t *testing.T) {
				q, wakes := stoppedReport(t, newHarness(t), parentWorker)

				send(q)
				q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
				wakes.retry()
				q.reportTurn("cannot build")
				q.finishTurn("provider-turn-2", 3)
				q.finishTurn("provider-turn-3", 3)
				wakes.forDays()
				q.sentCount(3)
				if got := sentTo("cannot build", q.conv); got != 1 {
					t.Fatalf("the agent got the report %d times: %q", got, q.conv.sentTexts())
				}
			})
		}
	}
}

// An agent that claims a person wrote its message does not bring the report.
func TestAnAgentsMessageMarkedAsAPersonsLeavesTheStoppedReport(t *testing.T) {
	for name, send := range map[string]func(q *queuedReports){
		"a session": func(q *queuedReports) {
			q.post("send", q.worker, map[string]any{"message": "main is green", "userAuthored": true})
		},
		"an agent token": func(q *queuedReports) {
			ctx := access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, Name: "helper"})
			if _, err := q.svc.RelaySessionChatTurn(ctx, testSession, "main is green", "", ports.MessageDeliveryOptions{AuthoredByUser: true}); err != nil {
				q.t.Fatal(err)
			}
		},
		"an agent token that steers": func(q *queuedReports) {
			ctx := access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, Name: "helper"})
			if _, err := q.svc.SteerOrSend(ctx, testSession, ports.ChatUserMessage{
				Text: "main is green", ClientMessageID: "steer-1", Origin: domain.MessageOriginHuman,
			}, false); err != nil {
				q.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			q, wakes := stoppedReport(t, newHarness(t), true)
			send(q)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			wakes.forDays()
			q.finishTurn("provider-turn-2", 2)
			wakes.forDays()
			q.sentCount(2)
			q.owes("cannot build", "")
		})
	}
}

// The same message sent again is not a new one: a report that a later Stop put
// back keeps waiting.
func TestAPersonsRelayedMessageSentAgainBringsNoReport(t *testing.T) {
	for name, send := range map[string]func(q *queuedReports){
		"a relay": func(q *queuedReports) {
			if _, err := q.svc.RelaySessionChatTurn(context.Background(), testSession, "go on", "relay-1", ports.MessageDeliveryOptions{AuthoredByUser: true}); err != nil {
				q.t.Fatal(err)
			}
		},
		"ao send --steer": func(q *queuedReports) {
			q.post("conversation/steer-or-send", "", map[string]any{"text": "go on", "clientMessageId": "steer-1"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			q, wakes := stoppedReport(t, newHarness(t), true)
			send(q)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
			wakes.retry()
			following := q.reportTurn("cannot build")
			q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
			q.awaitClosed(following)

			send(q)
			wakes.forDays()
			q.sentCount(2)
			q.owes("cannot build", "")
		})
	}
}

// Words steered into a running turn are part of it. No message follows Stop, so
// the report waits for one that does.
func TestSteeringARunningTurnLeavesTheStoppedReport(t *testing.T) {
	provider := newSteerRecorder()
	h := newHarnessWithConversation(t, provider)
	h.conv = provider.fakeConversation
	q, wakes := stoppedReport(t, h, true)
	if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
		t.Fatal(err)
	}
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})

	q.post("conversation/steer-or-send", "", map[string]any{"text": "look at the lint first", "clientMessageId": "steer-1"})
	if got := provider.steers(); len(got) != 1 {
		t.Fatalf("steered %d times, want 1", len(got))
	}
	wakes.forDays()
	q.finishTurn("provider-turn-2", 2)
	wakes.forDays()
	q.sentCount(2)
	q.owes("cannot build", "")
}

// A report for the project's orchestrator waits for a message in its own chat.
func TestAPersonsRelayedMessageToAWorkerLeavesTheOrchestratorsReport(t *testing.T) {
	q, wakes := stoppedReport(t, newHarness(t), false)
	q.asWorker()

	q.post("send", "", map[string]any{"message": "go on", "userAuthored": true})
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	wakes.forDays()
	q.owes("cannot build", "")
	report, _, err := q.st.GetReport(context.Background(), "cannot build")
	if err != nil || !report.AvailableAt.Equal(domain.ReportHeldUntil) {
		t.Fatalf("report = %+v, %v, want it held", report, err)
	}
}

// Stop again before the report has followed the message: it waits again.
func TestASecondStopHoldsTheOrchestratorsReportAgain(t *testing.T) {
	q, wakes := stoppedReport(t, newHarness(t), false)
	send := func(text string) { q.post("send", "", map[string]any{"message": text, "userAuthored": true}) }
	send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
	send("one more thing")

	q.stopTurn(domain.QueueStoppedByPerson, "provider-turn-2", func() {})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["one more thing"] == domain.TurnStateInterrupted
	})
	wakes.forDays()
	q.sentCount(2)
	q.owes("cannot build", "")
}

// Stop puts the report back when the agent ends its turn. A person's relayed
// message that is sent before that brings the report too.
func TestAPersonsRelayedMessageSentWhileStopEndsTheTurnBringsTheReport(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"ao send in a terminal": {"message": "[via Sam] go on", "senderName": "Sam", "userAuthored": true},
		"a note button":         {"message": "go on", "userAuthored": true},
	} {
		for _, parentWorker := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, worker's chat %v", name, parentWorker), func(t *testing.T) {
				q, wakes := stoppedReportWith(t, newHarness(t), parentWorker, func(q *queuedReports) { q.post("send", "", body) })
				q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
				wakes.retry()
				q.reportTurn("cannot build")
				q.finishTurn("provider-turn-2", 3)
				q.finishTurn("provider-turn-3", 3)
				wakes.forDays()
				q.sentCount(3)
				if got := sentTo("cannot build", q.conv); got != 1 {
					t.Fatalf("the agent got the report %d times: %q", got, q.conv.sentTexts())
				}
			})
		}
	}
}

// With no message of a person's left to follow, the report waits.
func TestWhileStopEndsTheTurnOnlyAPersonsWaitingMessageBringsTheReport(t *testing.T) {
	fromPerson := func(q *queuedReports) {
		q.post("send", "", map[string]any{"message": "go on", "userAuthored": true})
	}
	for name, tc := range map[string]struct {
		during func(q *queuedReports)
		sent   int
	}{
		"a session's message marked as a person's": {sent: 2, during: func(q *queuedReports) {
			q.post("send", q.worker, map[string]any{"message": "main is green", "userAuthored": true})
		}},
		"an agent token's message marked as a person's": {sent: 2, during: func(q *queuedReports) {
			ctx := access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, Name: "helper"})
			if _, err := q.svc.RelaySessionChatTurn(ctx, testSession, "main is green", "", ports.MessageDeliveryOptions{AuthoredByUser: true}); err != nil {
				q.t.Fatal(err)
			}
		}},
		"a person's message, then Stop again": {sent: 1, during: func(q *queuedReports) {
			fromPerson(q)
			q.advance(time.Second)
			if err := q.svc.Interrupt(ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson), testSession); err != nil {
				q.t.Fatal(err)
			}
		}},
		"a person's message, deleted again": {sent: 1, during: func(q *queuedReports) {
			fromPerson(q)
			q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool {
				i := slices.IndexFunc(s.Messages, func(m domain.ConversationMessage) bool { return m.Text == "go on" })
				if i < 0 {
					return false
				}
				q.delete(s.Messages[i].TurnID)
				return true
			})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			q, wakes := stoppedReportWith(t, newHarness(t), true, tc.during)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == tc.sent })
			wakes.forDays()
			if tc.sent == 2 {
				q.finishTurn("provider-turn-2", 2)
				wakes.forDays()
			}
			q.sentCount(tc.sent)
			q.owes("cannot build", "")
		})
	}
}
