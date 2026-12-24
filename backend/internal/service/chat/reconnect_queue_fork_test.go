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
	// A usage limit stores a hold, so the daemon has to see that turn end.
	seen := end != nil && !end.UsageLimitResetsAt.IsZero()
	if seen {
		event := *end
		event.Kind, event.ProviderTurnID = ports.ChatEventTurnCompleted, running.ProviderTurnID
		provider.emit(event)
		await(running.ID, end.TurnState)
	}
	svc.StopAll(ctx)
	if end != nil && !seen {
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

// replaceableDaemon is a new daemon that attaches to kept and can put a fresh
// agent in its place. The caller starts it with the returned config.
func (w waitingChat) replaceableDaemon(t *testing.T, kept ports.ChatConversation) (
	*chatsvc.Service, chatsvc.StartConfig, *fakeConversation, *atomic.Int32,
) {
	t.Helper()
	fresh := newFakeConversation()
	fresh.turnSeq = 10
	starts := &atomic.Int32{}
	var ids atomic.Int32
	svc := chatsvc.New(chatsvc.Options{
		Store: w.st, Reader: fullSnapshotReader(w.st), Sessions: w.st,
		Drivers: fakeRegistry{driver: reconnectingFakeDriver{fakeDriver: fakeDriver{
			resume: func(ports.ChatResumeConfig) (ports.ChatConversation, error) {
				if starts.Add(1) == 1 {
					return kept, nil
				}
				return fresh, nil
			},
		}}},
		Log:   slog.New(slog.DiscardHandler),
		NewID: func() string { return fmt.Sprintf("replaceable-%d", ids.Add(1)) },
	})
	t.Cleanup(func() { svc.StopAll(context.Background()) })
	config := chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex,
		WorkspacePath: t.TempDir(), ProviderConversationID: "thread-1",
	}
	svc.SetWakeCallback(func(ctx context.Context, id domain.SessionID) error {
		current, _, err := w.st.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if current.HibernatedAt != nil {
			if _, err := w.st.SetSessionHibernated(ctx, id, current.Revision, nil); err != nil {
				return err
			}
		}
		_, err = svc.Start(ctx, config)
		return err
	})
	record, _, err := w.st.GetSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	// An orchestrator is never stopped to reload a chat.
	record.Kind = domain.KindWorker
	record.Harness = domain.HarnessCodex
	record.Metadata.ProviderConversationID = "thread-1"
	record.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().UTC().Add(-time.Hour)}
	if err := w.st.UpdateSession(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	return svc, config, fresh, starts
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

// endingTurnConversation is midTurnConversation for a turn that ends. The Codex
// driver stops reporting the turn before it delivers the turn's end.
type endingTurnConversation struct {
	*liveReconnectedConversation
	ended atomic.Bool
}

func (c *endingTurnConversation) LiveTurnActive() bool { return !c.ended.Load() }

func (c *endingTurnConversation) end(state domain.TurnState, err error) {
	c.ended.Store(true)
	c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "own-turn", TurnState: state, Err: err})
}

// The daemon can also read that start and stop before saving it. The host does
// not send it again, so the turn's end is all the new daemon sees of the turn.
func TestLiveReconnectStartsWaitingMessagesWhenATurnItNeverRecordedEnds(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateCompleted})
	agent := &endingTurnConversation{liveReconnectedConversation: keptAgent()}
	waiting.reconnect(t, agent)

	assertNothingSent(t, agent.fakeConversation)
	agent.end(domain.TurnStateCompleted, nil)
	if got := awaitSentTexts(agent.fakeConversation, 1); !slices.Equal(got, []string{"second"}) {
		t.Fatalf("sent to the agent = %q, want the next message", got)
	}
}

func TestLiveReconnectKeepsAHeldQueueWhenATurnItNeverRecordedEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		before domain.TurnState // the last turn the daemon did record
		end    domain.TurnState
		err    error
	}{
		"it failed":              {before: domain.TurnStateCompleted, end: domain.TurnStateFailed, err: errors.New("provider broke")},
		"it was stopped":         {before: domain.TurnStateCompleted, end: domain.TurnStateInterrupted},
		"the turn before failed": {before: domain.TurnStateFailed, end: domain.TurnStateCompleted},
	} {
		t.Run(name, func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: tc.before})
			agent := &endingTurnConversation{liveReconnectedConversation: keptAgent()}
			waiting.reconnect(t, agent)

			agent.end(tc.end, tc.err)
			// A subagent finishing afterwards does not release the queue either.
			agent.emit(ports.ChatEvent{
				Kind: ports.ChatEventTurnCompleted, ProviderConversationID: "child-thread",
				ProviderTurnID: "child-turn", TurnState: domain.TurnStateCompleted,
			})
			assertNothingSent(t, agent.fakeConversation)
		})
	}
}

// A turn that did not complete holds the queue. The hold is not stored for a
// failure or a Stop, so a reconnect must not release it.
func TestLiveReconnectKeepsAHeldQueue(t *testing.T) {
	for name, end := range map[string]ports.ChatEvent{
		"failed turn":  {TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")},
		"stopped turn": {TurnState: domain.TurnStateInterrupted},
		"usage limit": {
			TurnState: domain.TurnStateFailed, Err: errors.New("you've hit your usage limit"),
			UsageLimitResetsAt: time.Now().Add(time.Hour),
		},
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
			svc, config, fresh, starts := waiting.replaceableDaemon(t, stale)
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

// Another process can have an imported chat open, or have written to it, while
// the daemon was down. The kept agent has not read that, so nothing is sent to
// it, and a later Send does not reach it either.
func TestLiveReconnectLeavesAChatAnotherProcessUsed(t *testing.T) {
	for name, open := range map[string]bool{"open": true, "wrote": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateCompleted})
			kept := &liveHibernationConversation{&hibernationConversation{fakeConversation: newFakeConversation()}}
			kept.turnSeq = 1
			svc, config, fresh, _ := waiting.replaceableDaemon(t, kept)
			var used atomic.Bool
			used.Store(true)
			var askedSince atomic.Pointer[time.Time]
			svc.SetOtherWriterCheck(func(_ context.Context, _ domain.SessionRecord, since time.Time) (bool, bool) {
				askedSince.CompareAndSwap(nil, &since)
				if !used.Load() {
					return false, false
				}
				return open, !open && !since.IsZero()
			})
			ctrl, err := svc.Start(ctx, config)
			if err != nil {
				t.Fatalf("reconnect Start: %v", err)
			}
			h := &harness{st: waiting.st, ctrl: ctrl, svc: svc}
			queued := func(want int) {
				t.Helper()
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					count := 0
					for _, turn := range s.Turns {
						if turn.State == domain.TurnStateQueued {
							count++
						}
					}
					return count == want
				})
			}

			assertNothingSent(t, kept.fakeConversation)
			queued(2)
			record, _, err := waiting.st.GetSession(ctx, testSession)
			if err != nil {
				t.Fatal(err)
			}
			if since := askedSince.Load(); since == nil || !since.Equal(record.CreatedAt) {
				t.Fatalf("asked about writes since %v, want the session's creation %v as Send does", since, record.CreatedAt)
			}
			if got := kept.calls.Load(); got != 0 {
				t.Fatalf("reconnect stopped the agent %d times, want it left alone", got)
			}

			later := ports.ChatUserMessage{Text: "later", ClientMessageID: "later"}
			if _, err := svc.Send(ctx, testSession, later); !errors.Is(err, chatsvc.ErrChatOpenElsewhere) {
				t.Fatalf("Send = %v, want open elsewhere", err)
			}
			queued(2)
			assertNothingSent(t, kept.fakeConversation)
			if open {
				return
			}

			// The other process has left, but the agent is not stopped while
			// messages wait. Once they are removed, Send reloads first.
			snapshot, err := waiting.st.LoadConversationSnapshot(ctx, ctrl.ConversationID())
			if err != nil {
				t.Fatal(err)
			}
			for _, turn := range snapshot.Turns {
				if turn.State != domain.TurnStateQueued {
					continue
				}
				if err := svc.CancelQueuedTurn(ctx, testSession, turn.ID); err != nil {
					t.Fatalf("remove waiting message: %v", err)
				}
			}
			if _, err := svc.Send(ctx, testSession, later); err != nil {
				t.Fatalf("Send after removing the waiting messages: %v", err)
			}
			if got := awaitSentTexts(fresh, 1); len(got) != 1 || strings.Count(got[0], "later") != 1 {
				t.Fatalf("sent to the reloaded agent = %q, want the new message once", got)
			}
			if sent := kept.sentTexts(); len(sent) != 0 || kept.calls.Load() != 1 {
				t.Fatalf("kept agent received %q after %d stops, want nothing and one stop", sent, kept.calls.Load())
			}
		})
	}
}
