package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionguard"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// automaticSenders are the ways a message nobody typed reaches a chat. Each sends
// "main is green".
var automaticSenders = map[string]func(q *queuedReports){
	"another agent's ao send": func(q *queuedReports) {
		q.post("send", q.worker, map[string]any{"message": "main is green", "senderSessionId": q.worker})
	},
	"another agent's ao send --steer": func(q *queuedReports) {
		q.post("conversation/steer-or-send", q.worker, map[string]any{"text": "main is green", "clientMessageId": "steer-1", "senderSessionId": q.worker})
	},
	"an event wake": func(q *queuedReports) {
		if err := newReportWakes(q.t, q.st, q.svc).reports.DeliverEvent(context.Background(), testProject, "main is green", "event-1"); err != nil {
			q.t.Fatal(err)
		}
	},
	"an event wake with a report": func(q *queuedReports) {
		q.report("tests pass")
		if err := newReportWakes(q.t, q.st, q.svc).reports.DeliverEvent(context.Background(), testProject, "main is green", "event-1"); err != nil {
			q.t.Fatal(err)
		}
	},
	"a coordination nudge": func(q *queuedReports) {
		outcome, err := q.nudges().NudgeCoordination(context.Background(), testSession, "main is green", "nudge-1")
		if err != nil || outcome != sessionguard.Sent {
			q.t.Fatalf("nudge = %v, %v", outcome, err)
		}
	},
	"a pull request's failed check": func(q *queuedReports) {
		const url = "https://github.com/example/repo/pull/1"
		pr := domain.PullRequest{URL: url, SessionID: testSession, Number: 1, UpdatedAt: time.Now().UTC()}
		nudges := q.nudges()
		if err := q.st.WritePR(context.Background(), pr, nil, nil); err != nil {
			q.t.Fatal(err)
		}
		if err := nudges.ApplyPRObservation(context.Background(), testSession, ports.PRObservation{
			Fetched: true, URL: url, Number: 1, CI: domain.CIFailing,
			Checks: []ports.PRCheckObservation{{Name: "build", CommitHash: "c1", Status: domain.PRCheckFailed, LogTail: "main is green"}},
		}); err != nil {
			q.t.Fatal(err)
		}
	},
}

// nudgeMessenger is the daemon's messenger for nudges.
type nudgeMessenger struct{ manager *sessionmanager.Manager }

func (m nudgeMessenger) Send(ctx context.Context, id domain.SessionID, message string) error {
	return m.manager.SendWithClientMessageID(ctx, id, message, ports.ClientMessageIDFromContext(ctx))
}

func (m nudgeMessenger) SendSemantic(ctx context.Context, id domain.SessionID, message, deliveryID string) error {
	_, err := m.manager.SendSemantic(ctx, id, message, deliveryID)
	return err
}

// nudges is what sends AO's own nudges, with the agent idle.
func (q *queuedReports) nudges() *lifecycle.Manager {
	q.t.Helper()
	record, _, err := q.st.GetSession(context.Background(), testSession)
	if err != nil {
		q.t.Fatal(err)
	}
	record.AutoInjectCI = true
	record.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().UTC()}
	if err := q.st.UpdateSession(context.Background(), record); err != nil {
		q.t.Fatal(err)
	}
	manager := sessionmanager.New(sessionmanager.Deps{Store: q.st, Chat: relayedChat{svc: q.svc}})
	nudges := lifecycle.New(q.st, nudgeMessenger{manager: manager})
	nudges.SetChatQueue(q.svc)
	return nudges
}

func (q *queuedReports) endRunningTurn(state domain.TurnState) {
	q.t.Helper()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: state})
	q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == state })
}

// A message nobody typed waits in the queue behind the person's held one, and
// goes to the agent once, with it.
func TestAnAutomaticMessageWaitsWithThePersonsHeldMessages(t *testing.T) {
	for name, sendIt := range automaticSenders {
		for _, state := range []domain.TurnState{domain.TurnStateFailed, domain.TurnStateRecovered, domain.TurnStateInterrupted} {
			t.Run(name+" after a turn that "+string(state), func(t *testing.T) {
				q := newQueuedReports(t)
				q.send("fix the login")
				q.endRunningTurn(state)

				sendIt(q)
				q.sentCount(1)

				q.send("go on")
				q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
				got := q.conv.sentTexts()[1]
				for _, once := range []string{"fix the login", "main is green", "go on"} {
					if strings.Count(got, once) != 1 {
						t.Fatalf("the agent is sent %q, want %q once", got, once)
					}
				}
			})
		}
	}
}

// Nobody is there to resume a queue of automatic messages only.
func TestAnAutomaticMessageReleasesAQueueWithoutThePersons(t *testing.T) {
	for name, sendIt := range automaticSenders {
		t.Run(name, func(t *testing.T) {
			q := newQueuedReports(t)
			if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed"); err != nil {
				t.Fatal(err)
			}
			q.failRunningTurn()

			sendIt(q)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			if got := q.conv.sentTexts()[1]; strings.Count(got, "CI failed") != 1 || strings.Count(got, "main is green") != 1 {
				t.Fatalf("the agent is sent %q", got)
			}
		})
	}
}

// A person's send from a plain terminal or an app button is carried as automation,
// and still releases what they left waiting.
func TestAPersonsRelayedMessageReleasesTheirHeldMessages(t *testing.T) {
	q := newQueuedReports(t)
	q.send("fix the login")
	q.failRunningTurn()

	q.post("send", "", map[string]any{"message": "[via ao send] go on", "userAuthored": true})
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	if got := q.conv.sentTexts()[1]; strings.Count(got, "fix the login") != 1 || strings.Count(got, "go on") != 1 {
		t.Fatalf("the agent is sent %q", got)
	}
}

// Deleting the person's last held message leaves nobody to send the automatic
// ones behind it, so they start a turn. Deleting another one sends nothing.
func TestDeletingThePersonsLastHeldMessageSendsTheAutomaticOnes(t *testing.T) {
	q := newQueuedReports(t)
	first := q.send("first")
	second := q.send("second")
	q.failRunningTurn()
	for range 2 { // The sender tries again, with the same id.
		if _, err := q.svc.RelayChatTurnWithID(context.Background(), testSession, "main is green", "nudge-1"); err != nil {
			t.Fatal(err)
		}
	}

	q.delete(first)
	q.sentCount(1)

	q.delete(second)
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.sentCount(2)
	if got := q.conv.sentTexts()[1]; got != "main is green" {
		t.Fatalf("the agent is sent %q", got)
	}
}

// Deleting an automatic message leaves the person's held one waiting, and the
// deleted one does not come back when its sender tries again. Worker reports on it
// move to the person's message.
func TestDeletingAnAutomaticMessageLeavesThePersonsHeld(t *testing.T) {
	q := newQueuedReports(t)
	typed := q.send("fix the login")
	q.failRunningTurn()
	nudge := func() string {
		t.Helper()
		turnID, err := q.svc.RelayChatTurnWithID(context.Background(), testSession, "main is green", "nudge-1")
		if err != nil {
			t.Fatal(err)
		}
		return turnID
	}
	remove := func(turnID string) {
		t.Helper()
		q.post("conversation/turns/"+turnID+"/cancel", "", map[string]any{})
	}
	remove(nudge())
	nudge()
	q.report("tests pass")
	if err := newReportWakes(t, q.st, q.svc).reports.DeliverEvent(context.Background(), testProject, "a release is out", "event-1"); err != nil {
		t.Fatal(err)
	}
	remove(q.reportTurn("tests pass"))
	q.owes("tests pass", typed)
	q.sentCount(1)

	q.send("go on")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	q.sentCount(2)
	got := q.conv.sentTexts()[1]
	if strings.Contains(got, "main is green") {
		t.Fatalf("the agent is sent the deleted message: %q", got)
	}
	for _, once := range []string{"fix the login", "tests pass", "go on"} {
		if strings.Count(got, once) != 1 {
			t.Fatalf("the agent is sent %q, want %q once", got, once)
		}
	}
}

// survivingAgent keeps running when the service stops.
type survivingAgent struct{ *liveReconnectedConversation }

func (survivingAgent) PreservesProviderOnClose() bool { return true }

// An automatic message that waits is still there, once, after the service restarts.
func TestAnAutomaticMessageThatWaitsArrivesOnceAcrossARestart(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")})
	ctx := context.Background()
	nudge := func(svc *chatsvc.Service) {
		t.Helper()
		if _, err := svc.RelayChatTurnWithID(ctx, testSession, "main is green", "nudge-1"); err != nil {
			t.Fatal(err)
		}
	}
	before := survivingAgent{keptAgent()}
	h := waiting.reconnect(t, before)
	nudge(h.svc)
	assertNothingSent(t, before.fakeConversation)
	h.svc.StopAll(ctx)

	after := keptAgent()
	svc, config, _, _ := waiting.replaceableDaemon(t, after)
	if _, err := svc.Start(ctx, config); err != nil {
		t.Fatal(err)
	}
	nudge(svc) // The sender never heard that it arrived.
	assertNothingSent(t, after.fakeConversation)

	if _, err := svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go on", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	got := awaitSentTexts(after.fakeConversation, 1)
	if len(got) != 1 || len(before.sentTexts()) != 0 {
		t.Fatalf("sent to the agent = %q, before the restart %q", got, before.sentTexts())
	}
	for _, once := range []string{"second", "third", "main is green", "go on"} {
		if strings.Count(got[0], once) != 1 {
			t.Fatalf("the agent is sent %q, want %q once", got[0], once)
		}
	}
}

// Deleting a message that nothing holds back starts nothing by itself.
func TestDeletingAMessageDuringATurnSendsNothing(t *testing.T) {
	q := newQueuedReports(t)
	typed := q.send("first")
	if _, err := q.svc.RelayChatTurn(context.Background(), testSession, "main is green"); err != nil {
		t.Fatal(err)
	}
	q.delete(typed)
	q.sentCount(1)
}

func TestAReportWaitsAfterATurnWithNoKnownEnd(t *testing.T) {
	for _, state := range []domain.TurnState{domain.TurnStateRecovered, domain.TurnStateInterrupted} {
		t.Run(string(state), func(t *testing.T) {
			q := newQueuedReports(t)
			q.send("fix the login")
			q.endRunningTurn(state)
			q.report("tests pass")

			newReportWakes(t, q.st, q.svc).retry()
			q.sentCount(1)
			q.owes("tests pass", "")
		})
	}
}

// A sleeping chat stays asleep: its wake would send everything that waits.
func TestAnAutomaticMessageDoesNotWakeAChatThatHoldsThePersonsMessages(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")})
	agent := keptAgent()
	svc, _, fresh, starts := waiting.replaceableDaemon(t, agent)
	ctx := context.Background()
	record, _, err := waiting.st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	asleep := time.Now().UTC()
	if applied, err := waiting.st.SetSessionHibernated(ctx, testSession, record.Revision, &asleep); err != nil || !applied {
		t.Fatalf("hibernate = %v, %v", applied, err)
	}

	if turnID, err := svc.RelayChatTurnWithID(ctx, testSession, "main is green", "nudge-1"); err != nil || turnID == "" {
		t.Fatalf("automatic message = %q, %v", turnID, err)
	}
	if err := svc.ReleaseQueued(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitForWake(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Controller(testSession); err == nil || starts.Load() != 0 {
		t.Fatalf("the automatic message started the agent (%d starts)", starts.Load())
	}

	if _, err := svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go on", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	got := awaitSentTexts(agent.fakeConversation, 1)
	if len(got) != 1 || len(fresh.sentTexts()) != 0 {
		t.Fatalf("sent to the agent = %q and %q, want one input", got, fresh.sentTexts())
	}
	for _, once := range []string{"second", "third", "main is green", "go on"} {
		if strings.Count(got[0], once) != 1 {
			t.Fatalf("the agent is sent %q, want %q once", got[0], once)
		}
	}
}

// The agent can refuse a steer because its turn is over before AO has read how it
// ended. The message waits behind the person's until that is known.
func TestAnAutomaticSteerRefusedAtATurnsEndWaitsForItsResult(t *testing.T) {
	for _, state := range []domain.TurnState{domain.TurnStateFailed, domain.TurnStateCompleted} {
		t.Run(string(state), func(t *testing.T) {
			h, provider := steerHarness(t)
			ctx := context.Background()
			if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "fix the login", Origin: domain.MessageOriginHuman}); err != nil {
				t.Fatal(err)
			}
			running := provider.sentTexts()
			provider.failWith(ports.ErrChatNoSteerableTurn)
			worker := otherSession(t, h.st, "Reporter", domain.SessionModeChat)
			if _, err := h.svc.SteerOrSend(ctx, testSession, ports.ChatUserMessage{
				Text: "main is green", ClientMessageID: "steer-1", SenderSessionID: string(worker),
			}, false); err != nil {
				t.Fatal(err)
			}
			if got := provider.sentTexts(); len(got) != len(running) {
				t.Fatalf("the agent is sent %q before the turn's end is known", got[len(running):])
			}

			provider.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: state})
			if state == domain.TurnStateFailed {
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == state })
				time.Sleep(50 * time.Millisecond)
				if got := provider.sentTexts(); len(got) != len(running) {
					t.Fatalf("the agent is sent %q after a failed turn", got[len(running):])
				}
				if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go on", Origin: domain.MessageOriginHuman}); err != nil {
					t.Fatal(err)
				}
			}
			h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(provider.sentTexts()) == len(running)+1 })
			got := provider.sentTexts()[len(running)]
			if strings.Count(got, "fix the login") != 1 || strings.Count(got, "main is green") != 1 {
				t.Fatalf("the agent is sent %q", got)
			}
		})
	}
}

// Steering wakes a sleeping chat, but does not send what the person left there.
func TestAnAutomaticSteerToASleepingChatWaits(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")})
	agent := keptAgent()
	svc, _, fresh, _ := waiting.replaceableDaemon(t, agent)
	ctx := context.Background()
	record, _, err := waiting.st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	asleep := time.Now().UTC()
	if applied, err := waiting.st.SetSessionHibernated(ctx, testSession, record.Revision, &asleep); err != nil || !applied {
		t.Fatalf("hibernate = %v, %v", applied, err)
	}
	worker := otherSession(t, waiting.st, "Reporter", domain.SessionModeChat)
	if _, err := svc.SteerOrSend(ctx, testSession, ports.ChatUserMessage{
		Text: "main is green", ClientMessageID: "steer-1", SenderSessionID: string(worker),
	}, false); err != nil {
		t.Fatal(err)
	}
	assertNothingSent(t, agent.fakeConversation)
	assertNothingSent(t, fresh)

	if _, err := svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go on", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	got := awaitSentTexts(agent.fakeConversation, 1)
	if len(got) != 1 {
		t.Fatalf("sent to the agent = %q, want one input", got)
	}
	for _, once := range []string{"second", "third", "main is green", "go on"} {
		if strings.Count(got[0], once) != 1 {
			t.Fatalf("the agent is sent %q, want %q once", got[0], once)
		}
	}
}
