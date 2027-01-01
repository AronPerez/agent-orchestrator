package chat_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// startRecordedTurn sends text and has the provider acknowledge it, returning
// AO's turn row for it.
func startRecordedTurn(t *testing.T, h *harness, conv *interruptRecorder, text, providerTurnID string) domain.ConversationTurn {
	t.Helper()
	turn, err := h.svc.Send(context.Background(), testSession, ports.ChatUserMessage{
		Text: text, ClientMessageID: "client-" + text, Origin: domain.MessageOriginHuman,
	})
	if err != nil {
		t.Fatalf("Send %q: %v", text, err)
	}
	conv.markActive(providerTurnID)
	conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: providerTurnID})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)[text] == domain.TurnStateRunning
	})
	return turn
}

// A Stop aimed at a turn that has since finished must not cancel the turn that
// started after it, even though that turn is now the one in flight.
func TestInterruptTurnDoesNotStopALaterTurn(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	ctx := context.Background()

	first := startRecordedTurn(t, h, conv, "first", "provider-turn-1")
	conv.emit(ports.ChatEvent{
		Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
		TurnState: domain.TurnStateCompleted,
	})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["first"] == domain.TurnStateCompleted
	})
	startRecordedTurn(t, h, conv, "second", "provider-turn-2")

	if err := h.svc.InterruptTurn(ctx, testSession, first.ID); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
		t.Fatalf("delayed Stop for a finished turn = %v, want ErrNoActiveTurn", err)
	}
	if got := conv.attemptCount(); got != 0 {
		t.Fatalf("provider interrupt attempts = %d; a delayed Stop reached the later turn", got)
	}
	snapshot := h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return true })
	if state := turnStateByText(t, snapshot)["second"]; state != domain.TurnStateRunning {
		t.Fatalf("later turn = %q, want it still running", state)
	}
}

// Stop pressed again after the first one landed answers "already stopped", not
// "nothing to stop", and does not reach the provider a second time.
func TestInterruptTurnAlreadyStoppedIsIdempotent(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	ctx := context.Background()

	turn := startRecordedTurn(t, h, conv, "long job", "provider-turn-1")
	if err := h.svc.InterruptTurn(ctx, testSession, turn.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	conv.emit(ports.ChatEvent{
		Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
		TurnState: domain.TurnStateInterrupted,
	})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["long job"] == domain.TurnStateInterrupted
	})

	if err := h.svc.InterruptTurn(ctx, testSession, turn.ID); !errors.Is(err, chatsvc.ErrTurnAlreadyStopped) {
		t.Fatalf("repeated Stop for a stopped turn = %v, want ErrTurnAlreadyStopped", err)
	}
	if got := conv.attemptCount(); got != 1 {
		t.Fatalf("provider interrupt attempts = %d, want 1", got)
	}
}

// The targeted Stop still stops the turn it names.
func TestInterruptTurnStopsTheNamedRunningTurn(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)

	turn := startRecordedTurn(t, h, conv, "long job", "provider-turn-1")
	if err := h.svc.InterruptTurn(context.Background(), testSession, turn.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	conv.activeMu.Lock()
	attempts := append([]string(nil), conv.attempts...)
	conv.activeMu.Unlock()
	if len(attempts) != 1 || attempts[0] != "provider-turn-1" {
		t.Fatalf("provider interrupt attempts = %v, want [provider-turn-1]", attempts)
	}
}

func TestInterruptTurnRejectsAnUnknownTurn(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	startRecordedTurn(t, h, conv, "long job", "provider-turn-1")

	err := h.svc.InterruptTurn(context.Background(), testSession, "not-a-turn")
	if !errors.Is(err, domain.ErrNoConversationTurn) {
		t.Fatalf("Stop for an unknown turn = %v, want ErrNoConversationTurn", err)
	}
	if got := conv.attemptCount(); got != 0 {
		t.Fatalf("provider interrupt attempts = %d, want 0", got)
	}
}

// Stop aimed at a message still waiting in the queue is not a Stop of the turn
// running ahead of it: that turn keeps running and the queue keeps its message.
func TestInterruptTurnForAQueuedMessageLeavesTheRunningTurnAlone(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	ctx := context.Background()

	startRecordedTurn(t, h, conv, "long job", "provider-turn-1")
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "next", ClientMessageID: "client-next", Origin: domain.MessageOriginHuman,
	})
	if err != nil || queued.State != domain.TurnStateQueued {
		t.Fatalf("queue behind the running turn: turn=%+v err=%v", queued, err)
	}

	if err := h.svc.InterruptTurn(ctx, testSession, queued.ID); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
		t.Fatalf("Stop for a queued message = %v, want ErrNoActiveTurn", err)
	}
	if got := conv.attemptCount(); got != 0 {
		t.Fatalf("provider interrupt attempts = %d; Stop for a queued message reached the running turn", got)
	}
	snapshot := h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return true })
	states := turnStateByText(t, snapshot)
	if states["long job"] != domain.TurnStateRunning || states["next"] != domain.TurnStateQueued {
		t.Fatalf("turn states = %v, want the running turn running and the message still queued", states)
	}
}

func TestInterruptTurnOnInterruptHookRunsOnlyForConfirmedActiveTurn(t *testing.T) {
	t.Run("active targeted stop invokes hook once and repeated stop does not re-invoke", func(t *testing.T) {
		conv := newInterruptRecorder()
		h := newHarnessWithConversation(t, conv)
		ctx := context.Background()

		turn := startRecordedTurn(t, h, conv, "long job", "provider-turn-1")
		if err := h.svc.InterruptTurn(ctx, testSession, turn.ID); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if got := h.interruptHookSessions(); len(got) != 1 || got[0] != testSession {
			t.Fatalf("OnInterrupt sessions = %v, want [%s]", got, testSession)
		}

		conv.emit(ports.ChatEvent{
			Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
			TurnState: domain.TurnStateInterrupted,
		})
		h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			return turnStateByText(t, s)["long job"] == domain.TurnStateInterrupted
		})

		if err := h.svc.InterruptTurn(ctx, testSession, turn.ID); !errors.Is(err, chatsvc.ErrTurnAlreadyStopped) {
			t.Fatalf("repeated Stop = %v, want ErrTurnAlreadyStopped", err)
		}
		if got := h.interruptHookSessions(); len(got) != 1 {
			t.Fatalf("repeated Stop invoked OnInterrupt again: %v", got)
		}
	})

	t.Run("stale stop for finished turn never cancels newer active turn", func(t *testing.T) {
		conv := newInterruptRecorder()
		h := newHarnessWithConversation(t, conv)
		ctx := context.Background()

		first := startRecordedTurn(t, h, conv, "first", "provider-turn-1")
		conv.emit(ports.ChatEvent{
			Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
			TurnState: domain.TurnStateCompleted,
		})
		h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			return turnStateByText(t, s)["first"] == domain.TurnStateCompleted
		})
		startRecordedTurn(t, h, conv, "second", "provider-turn-2")

		if err := h.svc.InterruptTurn(ctx, testSession, first.ID); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
			t.Fatalf("stale Stop = %v, want ErrNoActiveTurn", err)
		}
		if got := h.interruptHookSessions(); len(got) != 0 {
			t.Fatalf("stale Stop invoked OnInterrupt: %v", got)
		}
	})

	t.Run("unknown turn, queued turn, and idle untargeted stop do not invoke hook", func(t *testing.T) {
		conv := newInterruptRecorder()
		h := newHarnessWithConversation(t, conv)
		ctx := context.Background()

		if err := h.svc.Interrupt(ctx, testSession); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
			t.Fatalf("idle Interrupt = %v, want ErrNoActiveTurn", err)
		}
		if got := h.interruptHookSessions(); len(got) != 0 {
			t.Fatalf("idle Interrupt invoked OnInterrupt: %v", got)
		}

		startRecordedTurn(t, h, conv, "running", "provider-turn-1")
		queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
			Text: "queued", ClientMessageID: "client-queued", Origin: domain.MessageOriginHuman,
		})
		if err != nil || queued.State != domain.TurnStateQueued {
			t.Fatalf("queue message: turn=%+v err=%v", queued, err)
		}

		if err := h.svc.InterruptTurn(ctx, testSession, "unknown-turn"); !errors.Is(err, domain.ErrNoConversationTurn) {
			t.Fatalf("unknown turn Stop = %v, want ErrNoConversationTurn", err)
		}
		if err := h.svc.InterruptTurn(ctx, testSession, queued.ID); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
			t.Fatalf("queued turn Stop = %v, want ErrNoActiveTurn", err)
		}
		if got := h.interruptHookSessions(); len(got) != 0 {
			t.Fatalf("rejected Stops invoked OnInterrupt: %v", got)
		}
	})
}

func TestInterruptPreservingQueueKeepsQueuedHumanFollowUpForStuckReport(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	ctx := context.Background()

	startRecordedTurn(t, h, conv, "active work", "provider-turn-1")
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "human follow-up", ClientMessageID: "client-human-followup", Origin: domain.MessageOriginHuman,
	})
	if err != nil || queued.State != domain.TurnStateQueued {
		t.Fatalf("queue human follow-up: turn=%+v err=%v", queued, err)
	}

	if err := h.svc.InterruptPreservingQueue(ctx, testSession); err != nil {
		t.Fatalf("InterruptPreservingQueue: %v", err)
	}
	stuck, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text:            "worker stuck report",
		ClientMessageID: "report-batch:stuck-1",
		Origin:          domain.MessageOriginAutomation,
	})
	if err != nil || stuck.State != domain.TurnStateQueued {
		t.Fatalf("queue stuck report: turn=%+v err=%v", stuck, err)
	}

	conv.emit(ports.ChatEvent{
		Kind:           ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1",
		TurnState:      domain.TurnStateInterrupted,
	})

	snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		states := turnStateByText(t, s)
		return states["active work"] == domain.TurnStateInterrupted &&
			states["human follow-up"] == domain.TurnStateRunning
	})
	states := turnStateByText(t, snapshot)
	if states["human follow-up"] == domain.TurnStateInterrupted {
		t.Fatalf("human follow-up was marked interrupted: %v", states)
	}

	conv.emit(ports.ChatEvent{
		Kind:           ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-2",
		TurnState:      domain.TurnStateCompleted,
	})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["human follow-up"] == domain.TurnStateCompleted
	})

	dispatched := conv.sentTexts()
	if len(dispatched) != 2 {
		t.Fatalf("dispatched turns = %d (%v), want 2", len(dispatched), dispatched)
	}
	if got := strings.Count(strings.Join(dispatched, "\n"), "human follow-up"); got != 1 {
		t.Fatalf("human follow-up dispatched %d times in %v, want 1", got, dispatched)
	}
	if got := strings.Count(strings.Join(dispatched, "\n"), "worker stuck report"); got != 1 {
		t.Fatalf("worker stuck report dispatched %d times in %v, want 1", got, dispatched)
	}
}

func TestExplicitStopStillCancelsQueuedHumanFollowUp(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	ctx := context.Background()

	active := startRecordedTurn(t, h, conv, "active work", "provider-turn-1")
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "queued human", ClientMessageID: "client-queued-human", Origin: domain.MessageOriginHuman,
	})
	if err != nil || queued.State != domain.TurnStateQueued {
		t.Fatalf("queue human follow-up: turn=%+v err=%v", queued, err)
	}

	if err := h.svc.InterruptTurn(ctx, testSession, active.ID); err != nil {
		t.Fatalf("explicit Stop: %v", err)
	}
	conv.emit(ports.ChatEvent{
		Kind:           ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1",
		TurnState:      domain.TurnStateInterrupted,
	})

	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		states := turnStateByText(t, s)
		return states["active work"] == domain.TurnStateInterrupted &&
			states["queued human"] == domain.TurnStateInterrupted
	})
	if got := conv.sendCallCount(); got != 1 {
		t.Fatalf("dispatched turns = %d, want 1", got)
	}
}

func TestInterruptPreservingQueueHoldsQueueOnFailedTurn(t *testing.T) {
	conv := newInterruptRecorder()
	h := newHarnessWithConversation(t, conv)
	ctx := context.Background()

	startRecordedTurn(t, h, conv, "active work", "provider-turn-1")
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "human follow-up", ClientMessageID: "client-human-followup", Origin: domain.MessageOriginHuman,
	})
	if err != nil || queued.State != domain.TurnStateQueued {
		t.Fatalf("queue human follow-up: turn=%+v err=%v", queued, err)
	}

	if err := h.svc.InterruptPreservingQueue(ctx, testSession); err != nil {
		t.Fatalf("InterruptPreservingQueue: %v", err)
	}
	conv.emit(ports.ChatEvent{
		Kind:           ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1",
		TurnState:      domain.TurnStateFailed,
		Err:            errors.New("provider failure"),
	})

	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["active work"] == domain.TurnStateFailed
	})
	assertTurnStaysQueued(t, h, "human follow-up")
	if got := conv.sendCallCount(); got != 1 {
		t.Fatalf("dispatched turns = %d, want 1", got)
	}
}

func TestInterruptTurnLeavesParkedQueueAloneWhileIdle(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	relayParked(t, h, "first", "parked-first")
	relayParked(t, h, "second", "parked-second")
	head, err := h.st.NextQueuedTurn(ctx, h.ctrl.ConversationID())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.InterruptTurn(ctx, testSession, head.TurnID); !errors.Is(err, chatsvc.ErrNoActiveTurn) {
		t.Fatalf("Stop for a parked message = %v, want ErrNoActiveTurn", err)
	}
	if got := queuedTurns(t, h); got != 2 {
		t.Fatalf("remaining queued turns = %d, want both parked messages", got)
	}
}

func TestExitDoesNotSendQueueAfterInterruptedCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		preserve bool
		deliver  bool
	}{
		{"daemon interruption", true, true},
		{"daemon dropped control", true, false},
		{"person stopped turn", false, true},
		{"person dropped control", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conv := newInterruptRecorder()
			h := newHarnessWithConversation(t, conv)
			ctx := context.Background()
			active := startRecordedTurn(t, h, conv, "active work", "provider-turn-1")
			if tc.preserve {
				if err := h.svc.InterruptPreservingQueue(ctx, testSession); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := h.svc.InterruptTurn(ctx, testSession, active.ID); err != nil {
					t.Fatal(err)
				}
			}
			h.advance(time.Second)
			queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "queued after stop", ClientMessageID: "queued-after-stop", Origin: domain.MessageOriginHuman})
			if err != nil || queued.State != domain.TurnStateQueued {
				t.Fatalf("queue: %+v, %v", queued, err)
			}
			conv.mu.Lock()
			if tc.deliver {
				conv.onClose = func() {
					conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
				}
			}
			conv.mu.Unlock()
			if err := h.svc.ExitChat(ctx, testSession); err != nil {
				t.Fatal(err)
			}
			if got := conv.sentTexts(); len(got) != 1 {
				t.Errorf("provider received %v, want only active work", got)
			}
			snapshot, err := h.st.LoadConversationSnapshot(ctx, h.ctrl.ConversationID())
			if err != nil {
				t.Fatal(err)
			}
			// Controller cleanup fails the undelivered turn when completion is dropped.
			if got := turnStateByText(t, snapshot)["queued after stop"]; got != domain.TurnStateFailed {
				t.Errorf("queued state = %s, want failed as when completion is dropped", got)
			}
		})
	}
}

func TestFailedExitDoesNotStrandWaitingMessage(t *testing.T) {
	base := newFakeConversation()
	h := newHarnessWithConversation(t, &stuckConversation{fakeConversation: base, closeErr: errors.New("provider close failed")})
	t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running"}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting"})
	if err != nil || queued.State != domain.TurnStateQueued {
		t.Fatalf("queue = %+v, %v", queued, err)
	}
	stopCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if sent := base.sentTexts(); len(sent) == 2 {
			if sent[1] != "waiting" {
				t.Fatalf("sent = %v", sent)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("failed exit left the waiting message unsent: %v", base.sentTexts())
}

func TestFailedExitThenAbortHandoffResumesWaitingMessage(t *testing.T) {
	base := newFakeConversation()
	h := newHarnessWithConversation(t, &stuckConversation{fakeConversation: base, closeErr: errors.New("provider close failed")})
	t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running"}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting"}); err != nil {
		t.Fatal(err)
	}
	startTerminalSwitch(t, h)
	if err := h.svc.ArmChatHandoff(ctx, testSession, domain.SessionInterfaceTransitionInterrupt); err != nil {
		t.Fatal(err)
	}
	stopCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateCompleted
	})
	if got := base.sentTexts(); len(got) != 1 {
		t.Fatalf("sent before abort = %v", got)
	}
	h.svc.AbortChatHandoff(testSession)
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["waiting"] == domain.TurnStateRunning
	})
	if got := base.sentTexts(); len(got) != 2 || got[1] != "waiting" {
		t.Fatalf("sent after abort = %v", got)
	}
}

type closeErrorAfterCompletion struct{ *fakeConversation }

func (c *closeErrorAfterCompletion) Close() error {
	c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	return errors.New("provider close failed")
}

type closeErrorAfterHeldTurn struct {
	*fakeConversation
	state   domain.TurnState
	before  bool
	settled func()
}

func (c *closeErrorAfterHeldTurn) Close() error {
	if !c.before {
		c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: c.state})
		c.settled()
	}
	return errors.New("provider close failed")
}

func TestFailedExitKeepsPersonsMessageAfterUnfinishedTurn(t *testing.T) {
	for _, state := range []domain.TurnState{domain.TurnStateInterrupted, domain.TurnStateFailed} {
		for _, before := range []bool{true, false} {
			t.Run(string(state)+"/before="+strconv.FormatBool(before), func(t *testing.T) {
				base := newFakeConversation()
				conv := &closeErrorAfterHeldTurn{fakeConversation: base, state: state, before: before}
				h := newHarnessWithConversation(t, conv)
				t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
				ctx := context.Background()
				if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running", Origin: domain.MessageOriginHuman}); err != nil {
					t.Fatal(err)
				}
				base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					return turnStateByText(t, s)["running"] == domain.TurnStateRunning
				})
				if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting", Origin: domain.MessageOriginHuman}); err != nil {
					t.Fatal(err)
				}
				conv.settled = func() {
					h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return turnStateByText(t, s)["running"] == state })
				}
				if before {
					base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: state})
					conv.settled()
				}
				stopCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
					t.Fatal("exit unexpectedly succeeded")
				}
				deadline := time.Now().Add(500 * time.Millisecond)
				for time.Now().Before(deadline) {
					if sent := base.sentTexts(); len(sent) != 1 {
						t.Fatalf("sent after %s turn and failed exit = %v, want waiting message held", state, sent)
					}
					time.Sleep(10 * time.Millisecond)
				}
				snapshot, err := h.st.LoadConversationSnapshot(ctx, h.ctrl.ConversationID())
				if err != nil || turnStateByText(t, snapshot)["waiting"] != domain.TurnStateQueued {
					t.Fatalf("waiting message after failed exit = %+v, %v", snapshot.Turns, err)
				}
			})
		}
	}
}

type closeErrorAfterCompletionRefusing struct {
	*fakeConversation
	settled func()
}

func (c *closeErrorAfterCompletionRefusing) Close() error {
	c.mu.Lock()
	c.sendErr = errors.New("ACP conversation already has a turn in flight")
	c.mu.Unlock()
	c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	c.settled()
	return errors.New("provider close failed")
}

func TestFailedExitKeepsWaitingMessageWhenClosedProviderRefuses(t *testing.T) {
	base := newFakeConversation()
	conv := &closeErrorAfterCompletionRefusing{fakeConversation: base}
	h := newHarnessWithConversation(t, conv)
	t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	conv.settled = func() {
		h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			return turnStateByText(t, s)["running"] == domain.TurnStateCompleted
		})
	}
	stopCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		snapshot, err := h.st.LoadConversationSnapshot(ctx, h.ctrl.ConversationID())
		if err != nil || turnStateByText(t, snapshot)["waiting"] != domain.TurnStateQueued {
			t.Fatalf("waiting message after failed exit = %+v, %v", snapshot.Turns, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFailedExitHoldsCompletedQueueUntilNextMessage(t *testing.T) {
	base := newFakeConversation()
	h := newHarnessWithConversation(t, &closeErrorAfterCompletion{base})
	t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running"}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	stopCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateCompleted
	})
	if sent := base.sentTexts(); len(sent) != 1 {
		t.Fatalf("sent after failed exit = %v, want waiting message held", sent)
	}
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "next", ClientMessageID: "next", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatalf("next message: %v", err)
	}
	if sent := base.sentTexts(); len(sent) != 2 || !strings.Contains(sent[1], "waiting") || !strings.Contains(sent[1], "next") {
		t.Fatalf("sent after next message = %v, want both messages", sent)
	}
}

func TestFailedExitKeepsAutomaticMessageAfterCompletion(t *testing.T) {
	base := newFakeConversation()
	h := newHarnessWithConversation(t, &closeErrorAfterCompletion{base})
	t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "first report", ClientMessageID: "report", Origin: domain.MessageOriginAutomation}); err != nil {
		t.Fatal(err)
	}
	stopCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateCompleted
	})
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if sent := base.sentTexts(); len(sent) != 1 {
			t.Fatalf("automatic message sent without another event: %v", sent)
		}
		time.Sleep(10 * time.Millisecond)
	}
	snapshot, err := h.st.LoadConversationSnapshot(ctx, h.ctrl.ConversationID())
	if err != nil || turnStateByText(t, snapshot)["first report"] != domain.TurnStateQueued {
		t.Fatalf("automatic message after failed exit = %+v, %v", snapshot.Turns, err)
	}
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "next report", ClientMessageID: "next-report", Origin: domain.MessageOriginAutomation}); err != nil {
		t.Fatalf("next report: %v", err)
	}
	if sent := base.sentTexts(); len(sent) != 2 || !strings.Contains(sent[1], "first report") || !strings.Contains(sent[1], "next report") {
		t.Fatalf("sent after next report = %v, want both reports once", sent)
	}
}

func TestExitTimeoutWithoutCloseErrorKeepsQueue(t *testing.T) {
	base := newFakeConversation()
	h := newHarnessWithConversation(t, &stuckConversation{fakeConversation: base})
	t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running"}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting"}); err != nil {
		t.Fatal(err)
	}
	stopCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := h.svc.ExitChat(stopCtx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted}, ports.ChatEvent{Kind: ports.ChatEventMessageCompleted, ProviderTurnID: "provider-turn-1", ProviderItemID: "after-drain", Text: "after-drain"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		for _, message := range s.Messages {
			if message.Text == "after-drain" {
				return true
			}
		}
		return false
	})
	if sent := base.sentTexts(); len(sent) != 1 {
		t.Fatalf("sent = %v, want only running", sent)
	}
}

type closeErrorWithEndedStream struct{ *fakeConversation }

func (c *closeErrorWithEndedStream) Close() error {
	_ = c.fakeConversation.Close()
	return errors.New("provider close failed")
}

func TestExitErrorAfterStreamEndsDoesNotSendWaitingMessage(t *testing.T) {
	base := newFakeConversation()
	h := newHarnessWithConversation(t, &closeErrorWithEndedStream{base})
	ctx := context.Background()
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running"}); err != nil {
		t.Fatal(err)
	}
	base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["running"] == domain.TurnStateRunning
	})
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting"}); err != nil {
		t.Fatal(err)
	}
	base.mu.Lock()
	base.onClose = func() {
		base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	}
	base.mu.Unlock()
	if err := h.svc.ExitChat(ctx, testSession); err == nil {
		t.Fatal("exit unexpectedly succeeded")
	}
	if sent := base.sentTexts(); len(sent) != 1 {
		t.Fatalf("sent = %v, want only running", sent)
	}
}

func TestFailedShutdownOrKeptStopDoesNotSendWaitingMessage(t *testing.T) {
	for _, mode := range []string{"shutdown", "quit", "keep waiting"} {
		t.Run(mode, func(t *testing.T) {
			base := newFakeConversation()
			h := newHarnessWithConversation(t, &stuckConversation{fakeConversation: base, closeErr: errors.New("provider close failed")})
			t.Cleanup(func() { base.closeOnce.Do(func() { close(base.events) }) })
			ctx := context.Background()
			if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "running", ClientMessageID: "running"}); err != nil {
				t.Fatal(err)
			}
			base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				return turnStateByText(t, s)["running"] == domain.TurnStateRunning
			})
			if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "waiting", ClientMessageID: "waiting"}); err != nil {
				t.Fatal(err)
			}
			stopCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			switch mode {
			case "shutdown":
				h.svc.StopAll(stopCtx)
			case "quit":
				if err := h.svc.TerminateAll(stopCtx); err == nil {
					t.Error("quit unexpectedly succeeded")
				}
			case "keep waiting":
				if _, err := h.svc.StopChatKeepingWaiting(stopCtx, testSession); err == nil {
					t.Error("stop unexpectedly succeeded")
				}
			}
			base.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted}, ports.ChatEvent{Kind: ports.ChatEventMessageCompleted, ProviderTurnID: "provider-turn-1", ProviderItemID: "after-drain", Text: "after-drain"})
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				for _, m := range s.Messages {
					if m.Text == "after-drain" {
						return true
					}
				}
				return false
			})
			if sent := base.sentTexts(); len(sent) != 1 {
				t.Fatalf("sent = %v, want only running", sent)
			}
		})
	}
}
