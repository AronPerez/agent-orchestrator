package chat_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// endRunningTurn ends the turn the notes wait behind and waits until that is saved.
func (n *queuedNotes) endRunningTurn(state domain.TurnState) {
	n.t.Helper()
	n.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: state})
	n.awaitSnapshot(n.t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State.Terminal() })
}

// refuseSends has the agent answer every send with err, nil to take them again.
func (n *queuedNotes) refuseSends(err error) {
	n.conv.mu.Lock()
	defer n.conv.mu.Unlock()
	n.conv.sendErr = err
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
				n.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					turn, ok := turnByID(s, turnID)
					return ok && turn.State == domain.TurnStateFailed
				})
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
		n.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			turn, ok := turnByID(s, turnID)
			return ok && turn.State == domain.TurnStateFailed
		})
		// The notes come back right after the message is marked failed.
		time.Sleep(quietWait)
		n.refuseSends(nil)
	}
	n.has(n.send("first try"), 1)

	n.has(n.send("next"), 1)
	n.has(n.send("and then"), 0)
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
