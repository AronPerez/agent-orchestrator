package chat_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// endRunningTurn ends the turn the notes wait behind and waits until that is saved.
func (n *queuedNotes) endRunningTurn(state domain.TurnState) {
	n.t.Helper()
	n.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: state})
	n.awaitSnapshot(n.t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State.Terminal() })
}

// refuseSends has the agent answer every send with err, nil to take them again.
func (q *queuedReports) refuseSends(err error) {
	q.conv.mu.Lock()
	defer q.conv.mu.Unlock()
	q.conv.sendErr = err
}

// awaitFailed waits until the message in turnID has failed.
func (q *queuedReports) awaitFailed(turnID string) {
	q.t.Helper()
	q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool {
		turn, ok := turnByID(s, turnID)
		return ok && turn.State == domain.TurnStateFailed
	})
}

// Whatever empties the queue before the agent got the message leaves its notes
// owed, and the person's next message brings each one once.
func TestNotesOfAQueueTheAgentNeverGotGoWithTheNextMessage(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		on   func(t *testing.T) *harness
		drop func(n *queuedNotes)
	}{
		"switched to the terminal": {drop: func(n *queuedNotes) {
			if err := n.svc.PrepareChatHandoff(ctx, testSession, domain.SessionInterfaceTransitionInterrupt); err != nil {
				n.t.Fatal(err)
			}
			n.svc.AbortChatHandoff(testSession)
			n.endRunningTurn(domain.TurnStateInterrupted)
		}},
		"another agent forced": {
			on: func(t *testing.T) *harness { h, _, _ := newEditHarness(t, false); return h },
			drop: func(n *queuedNotes) {
				if _, err := n.svc.SwitchProviderReport(ctx, testSession, domain.ProviderSwitchRequest{
					TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "forced", Force: true,
				}); err != nil {
					n.t.Fatal(err)
				}
			},
		},
		"closed": {drop: func(n *queuedNotes) {
			stopChat(n.t, n.svc, testSession)
			n.reopen()
		}},
		"quit": {drop: func(n *queuedNotes) {
			if err := n.svc.TerminateAll(ctx); err != nil {
				n.t.Fatal(err)
			}
			n.restart()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.on == nil {
				tc.on = chatWithALastingAgent
			}
			n := queueNotesOn(t, tc.on(t))
			n.has(n.send("first try"), 1)

			tc.drop(n)

			n.has(n.send("next"), 1)
			n.has(n.send("and then"), 0)
		})
	}
}

// A queued message can fail while it is sent. Its notes come back only when the
// agent certainly got none of it: otherwise they could be told twice.
func TestNotesOfAFailedSendComeBackOnlyWhenItNeverArrived(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"refused":            {err: refusedError{msg: "not now"}, want: 1},
		"it may have got it": {err: errors.New("connection reset"), want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			n := newQueuedNotes(t)
			first := n.send("first try")
			second := n.send("sent in the same batch")
			n.refuseSends(tc.err)
			n.endRunningTurn(domain.TurnStateCompleted)
			for _, turnID := range []string{first, second} {
				n.awaitFailed(turnID)
			}
			n.refuseSends(nil)

			n.has(n.send("next"), tc.want)
			n.has(n.send("and then"), 0)
		})
	}
}

// The agent can refuse a queued message before its notes are marked given.
func TestNotesOfASendRefusedBeforeTheyAreMarkedGivenComeBack(t *testing.T) {
	n := newQueuedNotes(t)
	n.accepted = func(turnID string) {
		n.accepted = nil
		n.refuseSends(refusedError{msg: "not now"})
		n.endRunningTurn(domain.TurnStateCompleted)
		n.awaitFailed(turnID)
		// The notes come back right after the message is marked failed.
		time.Sleep(quietWait)
		n.refuseSends(nil)
	}
	n.has(n.send("first try"), 1)

	n.has(n.send("next"), 1)
	n.has(n.send("and then"), 0)
}

// A queued message can fail before anything is sent: its agent cannot start, the
// chat cannot wake, or the message is no longer valid.
func TestNotesOfAQueuedMessageThatFailsUnsentGoWithTheNextMessage(t *testing.T) {
	for name, fail := range map[string]func(t *testing.T) *queuedNotes{
		"its agent cannot start": func(t *testing.T) *queuedNotes { return failQueuedSwitch(t, nil) },
		"its agent cannot start and the one before does not come back": func(t *testing.T) *queuedNotes {
			n := failQueuedSwitch(t, errors.New("does not start either"))
			if n.svc.HasLiveChatController(testSession) {
				t.Fatal("the chat still has an agent")
			}
			n.reopen()
			return n
		},
		"the chat cannot wake":          func(t *testing.T) *queuedNotes { return failWake(t) },
		"sent now, but no longer valid": func(t *testing.T) *queuedNotes { return sendInvalidNow(t) },
	} {
		t.Run(name, func(t *testing.T) {
			n := fail(t)

			n.has(n.send("next"), 1)
			n.has(n.send("and then"), 0)
		})
	}
}

// failQueuedSwitch queues a message for another agent, which cannot start when
// its turn comes. The agent before it comes back unless restoreErr is set. The
// message carries reports.
func failQueuedSwitch(t *testing.T, restoreErr error, reports ...string) *queuedNotes {
	t.Helper()
	h, _, driver := newEditHarness(t, false)
	n := queueNotesOn(t, h)
	for _, note := range reports {
		n.report(note)
	}
	turn, switched, err := switchAndSend(context.Background(), h, testSession,
		domain.ProviderSwitchRequest{TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "other-agent", QueueWhenBusy: true},
		ports.ChatUserMessage{Text: "first try", ClientMessageID: "first try", Origin: domain.MessageOriginHuman})
	if err != nil || switched || turn.State != domain.TurnStateQueued {
		t.Fatalf("switch and send = %+v, switched %v, err %v, want it queued", turn, switched, err)
	}
	n.has(turn.ID, 1)
	driver.mu.Lock()
	driver.startErr, driver.resumeErr = errProviderSwitchTarget, restoreErr
	driver.mu.Unlock()
	n.endRunningTurn(domain.TurnStateCompleted)
	n.awaitFailed(turn.ID)
	return n
}

// failWake sends a message to an orchestrator that was stopped for a new prompt
// and cannot start because it is signed out. After that it can start again. The
// message carries reports, which must start nothing in between.
func failWake(t *testing.T, reports ...string) *queuedNotes {
	t.Helper()
	ctx := context.Background()
	resumed := newFakeConversation()
	resumed.turnSeq = 1
	h, before := hibernationHarnessWith(t, "", func(opts *chatsvc.Options) {
		driver := opts.Drivers.(fakeRegistry).driver.(fakeDriver)
		driver.resume = func(ports.ChatResumeConfig) (ports.ChatConversation, error) { return resumed, nil }
		opts.Drivers = fakeRegistry{driver: driver}
	})
	makeOrchestrator(t, h)
	n := queueNotesOn(t, h)
	n.endRunningTurn(domain.TurnStateCompleted)
	awaitWake := func() {
		if err := n.svc.WaitForWake(ctx, testSession); err != nil {
			t.Fatal(err)
		}
	}
	wakeOnNewRelease(t, h, before, ports.ErrChatAuthRequired)
	if err := n.svc.DrainQueued(ctx, testSession); err != nil { // the ended turn has let go of the agent
		t.Fatal(err)
	}
	if stopped, err := n.svc.RestartForNewPrompt(ctx, testSession); err != nil || !stopped {
		t.Fatalf("restart for a new prompt = %v, %v", stopped, err)
	}
	awaitWake()
	for _, note := range reports {
		n.report(note)
	}
	turnID := n.send("first try")
	n.has(turnID, 1)
	n.awaitFailed(turnID)
	awaitWake()
	if len(reports) > 0 {
		n.staysHeld(1, reports...)
	}
	wakeOnNewRelease(t, h, before, nil)
	return n
}

// sendInvalidNow sends a held message that cannot be read any more and carries reports.
func sendInvalidNow(t *testing.T, reports ...string) *queuedNotes {
	t.Helper()
	ctx := context.Background()
	n := newQueuedNotes(t)
	for _, note := range reports {
		n.report(note)
	}
	turnID := n.send("first try")
	n.has(turnID, 1)
	n.failRunningTurn()
	message := n.queued(turnID)
	if err := n.st.UpdateQueuedTurnMessage(ctx, n.ctrl.ConversationID(), turnID, message.Text, "{broken", message.Revision, n.now(),
		domain.ConversationQueuedEditDelivery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.svc.PromoteQueuedTurn(ctx, testSession, turnID); !errors.Is(err, chatsvc.ErrTurnNotQueued) {
		t.Fatalf("send now = %v, want %v", err, chatsvc.ErrTurnNotQueued)
	}
	n.awaitFailed(turnID)
	return n
}

// Sending now takes the queue along. When the agent refuses that, the queued
// messages fail with it.
func TestNotesTakenAlongByARefusedSendNowComeBack(t *testing.T) {
	h, provider := steerHarness(t)
	n := queueNotesOn(t, h)
	n.conv = provider.fakeConversation
	n.has(n.send("first try"), 1)
	provider.failWith(ports.ErrChatNoSteerableTurn)
	n.refuseSends(refusedError{msg: "not now"})
	if _, err := n.svc.SteerOrSend(context.Background(), testSession, ports.ChatUserMessage{
		Text: "now", ClientMessageID: "now", Origin: domain.MessageOriginHuman,
	}, false); err == nil {
		t.Fatal("the agent took the message")
	}
	n.refuseSends(nil)

	n.has(n.send("next"), 1)
	n.has(n.send("and then"), 0)
}

// A move carries the queued text along, notes included, so they stay given.
func TestNotesThatMoveWithTheChatStayGiven(t *testing.T) {
	ctx := context.Background()
	n := newQueuedNotes(t)
	n.send("first try")
	var kept []domain.SessionTransferMessage
	if err := n.svc.HoldChatForMove(ctx, testSession, true, func(messages []domain.SessionTransferMessage) error {
		kept = messages
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 {
		t.Fatalf("kept %+v, want the queued message", kept)
	}
	// The move is given up, so the chat gets its message back.
	n.svc.AbortChatHandoff(testSession)
	back, err := n.svc.RelaySessionChatTurn(ctx, testSession, kept[0].Text, "returned", ports.MessageDeliveryOptions{AuthoredByUser: true})
	if err != nil {
		t.Fatal(err)
	}
	n.has(back, 1)
	n.has(n.send("next"), 0)
}
