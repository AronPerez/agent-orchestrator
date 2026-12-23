package chat_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// quietWait is how long a test watches for a message that must not be sent.
const quietWait = 300 * time.Millisecond

// midTurnConversation is a kept agent that is working on a turn of its own.
type midTurnConversation struct{ *liveReconnectedConversation }

func (midTurnConversation) LiveTurnActive() bool { return true }

type waitingChat struct {
	st      *store.Store
	running domain.ConversationTurn
}

// leaveMessagesWaiting runs a chat with one turn and two messages queued behind
// it, ends the turn with end (nil leaves it running), and detaches the daemon
// before it takes the next message.
func leaveMessagesWaiting(t *testing.T, end *ports.ChatEvent) waitingChat {
	t.Helper()
	ctx := context.Background()
	st := openStore(t)
	provider := &terminatingConversation{fakeConversation: newFakeConversation()}
	var ids atomic.Int32
	svc := chatsvc.New(chatsvc.Options{
		Store: st, Reader: fullSnapshotReader(st), Sessions: st,
		Drivers: fakeRegistry{driver: fakeDriver{conv: provider}},
		Log:     slog.New(slog.DiscardHandler),
		NewID:   func() string { return fmt.Sprintf("before-restart-%d", ids.Add(1)) },
	})
	ctrl, err := svc.Start(ctx, chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex,
		WorkspacePath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	send := func(text string) domain.ConversationTurn {
		t.Helper()
		turn, err := ctrl.Send(ctx, ports.ChatUserMessage{Text: text, ClientMessageID: text, Origin: domain.MessageOriginHuman})
		if err != nil {
			t.Fatalf("Send %s: %v", text, err)
		}
		return turn
	}
	h := &harness{st: st, ctrl: ctrl}
	await := func(turnID string, state domain.TurnState) {
		t.Helper()
		h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			turn, ok := turnByID(s, turnID)
			return ok && turn.State == state
		})
	}
	running := send("first")
	provider.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: running.ProviderTurnID})
	await(running.ID, domain.TurnStateRunning)
	for _, text := range []string{"second", "third"} {
		if turn := send(text); turn.State != domain.TurnStateQueued {
			t.Fatalf("Send %s = %s, want queued", text, turn.State)
		}
	}
	svc.StopAll(ctx)
	if end != nil {
		// Write the end of the turn by hand: the daemon died right after saving
		// it, before it took the next message.
		message := ""
		if end.Err != nil {
			message = end.Err.Error()
		}
		if err := st.SettleTurnByID(ctx, running.ID, end.TurnState, message, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	return waitingChat{st: st, running: running}
}

// reconnect starts a new daemon on the same chat, attached to conv.
func (w waitingChat) reconnect(t *testing.T, conv ports.ChatConversation) *harness {
	t.Helper()
	var ids atomic.Int32
	svc := chatsvc.New(chatsvc.Options{
		Store: w.st, Reader: fullSnapshotReader(w.st), Sessions: w.st,
		Drivers: fakeRegistry{driver: fakeDriver{conv: conv}},
		Log:     slog.New(slog.DiscardHandler),
		NewID:   func() string { return fmt.Sprintf("after-restart-%d", ids.Add(1)) },
	})
	t.Cleanup(func() { svc.StopAll(context.Background()) })
	ctrl, err := svc.Start(context.Background(), chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex,
		WorkspacePath: t.TempDir(), ProviderConversationID: "thread-1",
	})
	if err != nil {
		t.Fatalf("reconnect Start: %v", err)
	}
	return &harness{st: w.st, ctrl: ctrl, svc: svc}
}

func keptAgent() *liveReconnectedConversation {
	fake := newFakeConversation()
	fake.turnSeq = 10 // ids the daemon before the restart never used
	return &liveReconnectedConversation{nativeHistoryConversation: &nativeHistoryConversation{fakeConversation: fake}}
}

func assertNothingSent(t *testing.T, conv *fakeConversation) {
	t.Helper()
	time.Sleep(quietWait)
	if got := conv.sentTexts(); len(got) != 0 {
		t.Fatalf("sent to the agent = %q, want nothing", got)
	}
}

func TestLiveReconnectStartsTheNextWaitingMessage(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateCompleted})
	agent := keptAgent()
	h := waiting.reconnect(t, agent)

	if got := awaitSentTexts(agent.fakeConversation, 1); !slices.Equal(got, []string{"second"}) {
		t.Fatalf("sent to the agent = %q, want the next message", got)
	}
	time.Sleep(quietWait)
	if got := agent.sentTexts(); len(got) != 1 {
		t.Fatalf("sent to the agent = %q, want one message while its turn runs", got)
	}
	agent.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-11"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-11", TurnState: domain.TurnStateCompleted},
	)
	if got := awaitSentTexts(agent.fakeConversation, 2); !slices.Equal(got, []string{"second", "third"}) {
		t.Fatalf("sent to the agent = %q, want each message once, in order", got)
	}
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return !slices.ContainsFunc(s.Turns, func(turn domain.ConversationTurn) bool {
			return turn.State == domain.TurnStateQueued
		})
	})
}

func TestLiveReconnectWaitsForTheRunningTurn(t *testing.T) {
	waiting := leaveMessagesWaiting(t, nil)
	agent := keptAgent()
	waiting.reconnect(t, agent)

	assertNothingSent(t, agent.fakeConversation)
	agent.emit(ports.ChatEvent{
		Kind: ports.ChatEventTurnCompleted, ProviderTurnID: waiting.running.ProviderTurnID, TurnState: domain.TurnStateCompleted,
	})
	// A completed turn takes everything waiting as one input.
	got := awaitSentTexts(agent.fakeConversation, 1)
	if len(got) != 1 || strings.Count(got[0], "second") != 1 || strings.Count(got[0], "third") != 1 {
		t.Fatalf("sent to the agent = %q, want both messages once", got)
	}
}

// The daemon can miss the start of a turn the agent began on its own. Only the
// chat host knows of it then.
func TestLiveReconnectDoesNotSendIntoATurnOnlyTheAgentKnowsOf(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateCompleted})
	agent := keptAgent()
	waiting.reconnect(t, midTurnConversation{agent})

	assertNothingSent(t, agent.fakeConversation)
	agent.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "own-turn"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "own-turn", TurnState: domain.TurnStateCompleted},
	)
	if got := awaitSentTexts(agent.fakeConversation, 1); len(got) != 1 {
		t.Fatalf("sent to the agent = %q, want the waiting messages after its turn", got)
	}
}

// A turn that did not complete holds the queue. The hold is not stored for a
// failure or a Stop, so a reconnect must not release it.
func TestLiveReconnectKeepsAHeldQueue(t *testing.T) {
	for name, end := range map[string]ports.ChatEvent{
		"failed turn":  {TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")},
		"stopped turn": {TurnState: domain.TurnStateInterrupted},
		"usage limit":  {TurnState: domain.TurnStateFailed, Err: errors.New("You've hit your usage limit.")},
	} {
		t.Run(name, func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &end)
			agent := keptAgent()
			waiting.reconnect(t, agent)
			assertNothingSent(t, agent.fakeConversation)
		})
	}
}

func TestLiveReconnectWithAStaleEndpoint(t *testing.T) {
	for name, tc := range map[string]struct {
		state domain.TurnState
		sends bool
	}{
		"completed turn": {state: domain.TurnStateCompleted, sends: true},
		"failed turn":    {state: domain.TurnStateFailed},
		"stopped turn":   {state: domain.TurnStateInterrupted},
	} {
		t.Run(name, func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: tc.state})
			stale := &staleEndpointConversation{
				hibernationConversation: &hibernationConversation{fakeConversation: newFakeConversation()},
				reconnected:             true,
			}
			stale.needsRefresh.Store(true)
			fresh := newFakeConversation()
			fresh.turnSeq = 10
			var starts atomic.Int32
			driver := reconnectingFakeDriver{fakeDriver: fakeDriver{
				resume: func(ports.ChatResumeConfig) (ports.ChatConversation, error) {
					if starts.Add(1) == 1 {
						return stale, nil
					}
					return fresh, nil
				},
			}}
			var ids atomic.Int32
			svc := chatsvc.New(chatsvc.Options{
				Store: waiting.st, Reader: fullSnapshotReader(waiting.st), Sessions: waiting.st,
				Drivers: fakeRegistry{driver: driver},
				Log:     slog.New(slog.DiscardHandler),
				NewID:   func() string { return fmt.Sprintf("stale-%d", ids.Add(1)) },
			})
			t.Cleanup(func() { svc.StopAll(context.Background()) })
			workDir := t.TempDir()
			config := chatsvc.StartConfig{
				SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex,
				WorkspacePath: workDir, ProviderConversationID: "thread-1",
			}
			svc.SetWakeCallback(func(ctx context.Context, id domain.SessionID) error {
				current, _, err := waiting.st.GetSession(ctx, id)
				if err != nil {
					return err
				}
				if current.HibernatedAt != nil {
					if _, err := waiting.st.SetSessionHibernated(ctx, id, current.Revision, nil); err != nil {
						return err
					}
				}
				_, err = svc.Start(ctx, config)
				return err
			})
			record, _, err := waiting.st.GetSession(context.Background(), testSession)
			if err != nil {
				t.Fatal(err)
			}
			record.Harness = domain.HarnessCodex
			record.Metadata.ProviderConversationID = "thread-1"
			if err := waiting.st.UpdateSession(context.Background(), record); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Start(context.Background(), config); err != nil {
				t.Fatalf("reconnect Start: %v", err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for starts.Load() < 2 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if starts.Load() != 2 {
				t.Fatalf("provider starts = %d, want the stale one replaced", starts.Load())
			}
			if tc.sends {
				awaitSentTexts(fresh, 1)
				time.Sleep(quietWait)
				got := fresh.sentTexts()
				if len(got) != 1 || strings.Count(got[0], "second") != 1 || strings.Count(got[0], "third") != 1 {
					t.Fatalf("sent to the new agent = %q, want both messages once", got)
				}
			} else {
				assertNothingSent(t, fresh)
			}
			if got := stale.sentTexts(); len(got) != 0 {
				t.Fatalf("sent to the stale agent = %q, want nothing", got)
			}
		})
	}
}
