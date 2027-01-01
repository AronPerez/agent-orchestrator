package chat_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/cdc"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
	"github.com/aoagents/agent-orchestrator/backend/pkg/orchestratorv2"
)

const typedLater = "update all four workers"

func automatic(text string) ports.ChatUserMessage {
	return ports.ChatUserMessage{Text: text, ClientMessageID: "id:" + text, Origin: domain.MessageOriginAutomation}
}

func typed(text string) ports.ChatUserMessage {
	return ports.ChatUserMessage{Text: text, ClientMessageID: "id:" + text, Origin: domain.MessageOriginHuman}
}

func forAnotherAgent(message ports.ChatUserMessage) ports.ChatUserMessage {
	message.QueuedProviderSwitch = `{"targetHarness":"codex","idempotencyKey":"` + message.ClientMessageID + `"}`
	return message
}

// heldBehindAFailedTurn queues messages behind a turn that then fails, and returns their turns.
func heldBehindAFailedTurn(t *testing.T, messages ...ports.ChatUserMessage) (*harness, *steerRecorder, []string) {
	t.Helper()
	h, provider := steerHarness(t)
	return h, provider, queueAndFail(t, h, provider, nil, messages...)
}

// heldAtAUsageLimit does the same with a turn that ends at a usage limit, which also stores a hold on the queue.
func heldAtAUsageLimit(t *testing.T, wrap func(*store.Store) chatsvc.Store, messages ...ports.ChatUserMessage) (*harness, *steerRecorder, []string) {
	t.Helper()
	h, provider := steerHarnessWithStore(t, wrap)
	turns := queueAndFail(t, h, provider, errors.New("You've hit your usage limit"), messages...)
	assertStoredHold(t, h, true)
	return h, provider, turns
}

func queueAndFail(t *testing.T, h *harness, provider *steerRecorder, failure error, messages ...ports.ChatUserMessage) []string {
	t.Helper()
	var turns []string
	for _, message := range messages {
		h.advance(time.Second)
		turn, err := h.svc.Send(context.Background(), testSession, message)
		if err != nil || turn.State != domain.TurnStateQueued {
			t.Fatalf("queue %q = %s, %v", message.Text, turn.State, err)
		}
		turns = append(turns, turn.ID)
	}
	provider.emit(ports.ChatEvent{
		Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateFailed, Err: failure,
	})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)["do the long thing"] == domain.TurnStateFailed
	})
	return turns
}

func assertStoredHold(t *testing.T, h *harness, want bool) {
	t.Helper()
	if held, err := h.st.ConversationQueueHeld(context.Background(), h.ctrl.ConversationID(), h.now()); err != nil || held != want {
		t.Fatalf("stored hold = %v, %v, want %v", held, err, want)
	}
}

// assertOneTurn checks that input is one turn made of these messages, in this order.
func assertOneTurn(t *testing.T, input string, want ...string) {
	t.Helper()
	var got []string
	for _, item := range parseDeliveredBatch(t, input) {
		got = append(got, item.Text)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the turn holds %q, want %q", got, want)
	}
}

func endTurn(t *testing.T, h *harness, provider *steerRecorder, n int) {
	t.Helper()
	provider.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: providerTurn(n), TurnState: domain.TurnStateCompleted})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return slices.ContainsFunc(s.Turns, func(turn domain.ConversationTurn) bool {
			return turn.ProviderTurnID == providerTurn(n) && turn.State == domain.TurnStateCompleted
		})
	})
}

func (h *harness) queueOrder(t *testing.T) []string {
	t.Helper()
	queue, err := h.st.ListQueuedBatch(context.Background(), h.ctrl.ConversationID(), 0)
	if err != nil && !errors.Is(err, domain.ErrNoQueuedTurn) {
		t.Fatal(err)
	}
	var ids []string
	for _, queued := range queue {
		ids = append(ids, queued.TurnID)
	}
	return ids
}

// A turn takes everything that waits, the person's messages first. So messages that
// nobody typed do not keep the person's own one from being sent now.
func TestSendNowSendsATypedMessageQueuedBehindAutomaticOnes(t *testing.T) {
	for name, before := range map[string][]ports.ChatUserMessage{
		"one": {automatic("main is green")},
		"two": {automatic("main is green"), automatic("checks passed")},
	} {
		t.Run(name, func(t *testing.T) {
			h, provider, turns := heldBehindAFailedTurn(t, append(slices.Clone(before), typed(typedLater))...)

			result, err := h.svc.PromoteQueuedTurn(context.Background(), testSession, turns[len(turns)-1])
			if err != nil || result.ProviderTurnID == "" {
				t.Fatalf("send the typed message now = %+v, %v", result, err)
			}
			sent := provider.sentTexts()
			if len(sent) != 2 {
				t.Fatalf("the agent is sent %q, want one more turn", sent)
			}
			want := []string{typedLater}
			for _, message := range before {
				want = append(want, message.Text)
			}
			assertOneTurn(t, sent[1], want...)
		})
	}
}

// An Orchestrator V2 gives the user's message a turn of its own. An earlier request of
// theirs that it stopped waits in front of it, and would go alone.
func TestSendNowInAnOrchestratorV2SendsTheTypedMessageAlone(t *testing.T) {
	for name, before := range map[string]ports.ChatUserMessage{
		"behind an automatic message": automatic("main is green"),
		"behind a resumed request":    automatic("plan the release\n\n" + orchestratorv2.ResumeNote),
	} {
		t.Run(name, func(t *testing.T) {
			h, provider, turns := heldBehindAFailedTurn(t, before, typed(typedLater))
			h.v2.Store(true)

			if _, err := h.svc.PromoteQueuedTurn(context.Background(), testSession, turns[1]); err != nil {
				t.Fatalf("send the typed message now: %v", err)
			}
			if sent := provider.sentTexts(); len(sent) != 2 || sent[1] != typedLater {
				t.Fatalf("the agent is sent %q, want the typed message alone", sent)
			}
			assertTurnStaysQueued(t, h, before.Text)
			endTurn(t, h, provider, 2)
			h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(provider.sentTexts()) == 3 })
			endTurn(t, h, provider, 3)
			if sent := provider.sentTexts(); len(sent) != 3 || sent[2] != before.Text || len(h.queueOrder(t)) != 0 {
				t.Fatalf("the agent is sent %q, want what waited next, once", sent)
			}
		})
	}
}

// While a stopped turn is cleaned up the queue waits, and its next drain takes one
// message only. That is the one the user chose.
func TestSendNowDuringTheCleanupOfAStopSendsTheTypedMessageFirst(t *testing.T) {
	h, provider := steerHarness(t)
	ctx := context.Background()
	running, err := h.st.TurnByProviderID(ctx, h.ctrl.ConversationID(), "provider-turn-1")
	if err != nil {
		t.Fatal(err)
	}
	err = h.svc.InterruptTurnWithCleanup(ctx, testSession, running.ID, func() error {
		var last domain.ConversationTurn
		for _, message := range []ports.ChatUserMessage{automatic("main is green"), typed(typedLater)} {
			h.advance(time.Second)
			if last, err = h.svc.Send(ctx, testSession, message); err != nil || last.State != domain.TurnStateQueued {
				t.Fatalf("queue %q = %s, %v", message.Text, last.State, err)
			}
		}
		provider.emit(ports.ChatEvent{
			Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted,
		})
		h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return h.ctrl.QueuedSwitchDeferred() })
		if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, last.ID); err != nil {
			t.Fatalf("send the typed message now: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("InterruptTurnWithCleanup: %v", err)
	}
	h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(provider.sentTexts()) >= 2 })
	if sent := provider.sentTexts(); !strings.HasPrefix(sent[1], typedLater) {
		t.Fatalf("the agent is sent %q, want what was typed first", sent)
	}
}

// What is refused stays as it was: nothing is sent, and the queue keeps its order and its hold.
func TestSendNowRefusesWhatMayNotGoFirst(t *testing.T) {
	brief := typed("the brief")
	brief.ClientMessageID, brief.SenderSessionID = domain.SessionBriefClientIDPrefix+"1", "p1-9"
	for name, tc := range map[string]struct {
		messages []ports.ChatUserMessage
		v2       bool
	}{
		"a second typed message":                        {messages: []ports.ChatUserMessage{automatic("main is green"), typed("first"), typed("second")}},
		"a second typed message in an Orchestrator V2":  {messages: []ports.ChatUserMessage{automatic("main is green"), typed("first"), typed("second")}, v2: true},
		"an automatic message behind another":           {messages: []ports.ChatUserMessage{automatic("main is green"), automatic("checks passed")}},
		"a typed message behind a session's brief":      {messages: []ports.ChatUserMessage{brief, typed("first")}},
		"a typed message behind one for another agent":  {messages: []ports.ChatUserMessage{automatic("main is green"), forAnotherAgent(typed("first")), typed("second")}},
		"a typed message for another agent":             {messages: []ports.ChatUserMessage{automatic("main is green"), forAnotherAgent(typed("first"))}},
		"a session's brief behind an automatic message": {messages: []ports.ChatUserMessage{automatic("main is green"), brief}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h, provider, turns := heldAtAUsageLimit(t, func(st *store.Store) chatsvc.Store { return st }, tc.messages...)
			h.v2.Store(tc.v2)

			_, err := h.svc.PromoteQueuedTurn(ctx, testSession, turns[len(turns)-1])
			if !errors.Is(err, chatsvc.ErrTurnNotNextQueued) {
				t.Fatalf("send now = %v, want ErrTurnNotNextQueued", err)
			}
			if sent := provider.sentTexts(); len(sent) != 1 {
				t.Fatalf("the agent is sent %q, want only the failed turn", sent)
			}
			if order := h.queueOrder(t); !slices.Equal(order, turns) {
				t.Fatalf("queue = %v, want %v", order, turns)
			}
			assertStoredHold(t, h, true)
		})
	}
}

// The request here is one the user really stopped with a newer message, so it is a retry of that stopped turn.
func TestSendNowKeepsARequestTheUserStoppedEarlier(t *testing.T) {
	const earlier, newest, next = "Run every test.", "What is the weather?", "And tomorrow?"
	r := newUserFirstRig(t, false)
	r.hold(t, 100*time.Millisecond)
	r.end(t, 1, domain.TurnStateCompleted)
	r.started(t, 2)
	r.end(t, 2, domain.TurnStateCompleted)
	r.quiet(t)
	r.send(t, earlier, domain.MessageOriginHuman)
	r.started(t, 3)
	r.awaitTool(t, 3, domain.ActivityStatusRunning)
	r.send(t, newest, domain.MessageOriginHuman)
	r.started(t, 4)
	r.hold(t, time.Minute)
	typedTurn := r.send(t, next, domain.MessageOriginHuman)
	r.end(t, 4, domain.TurnStateFailed)
	r.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return turnStateByText(t, s)[newest] == domain.TurnStateFailed
	})
	if order := r.queueOrder(t); len(order) != 2 || order[1] != typedTurn.ID {
		t.Fatalf("queue = %v, want the stopped request and then %s", order, typedTurn.ID)
	}

	if _, err := r.svc.PromoteQueuedTurn(context.Background(), testSession, typedTurn.ID); err != nil {
		t.Fatalf("send the typed message now: %v", err)
	}
	if sent := r.awaitSent(t, 5); sent[4] != next {
		t.Fatalf("the agent is sent %q, want the typed message alone", sent[4])
	}
	r.started(t, 5)
	r.end(t, 5, domain.TurnStateCompleted)
	if sent := r.awaitSent(t, 6); !strings.HasPrefix(sent[5], earlier) || !strings.HasSuffix(sent[5], orchestratorv2.ResumeNote) {
		t.Fatalf("then came %q, want the stopped request again", sent[5])
	}
	r.started(t, 6)
	r.end(t, 6, domain.TurnStateCompleted)
	r.quiet(t)
	if sent := r.provider.sentTexts(); len(sent) != 6 {
		t.Fatalf("the agent is sent %q, want the stopped request once more only", sent)
	}
}

// sendNowStore runs a hook once the order is stored, and fails one later step on demand.
type sendNowStore struct {
	*store.Store
	moved                    func()
	releaseFails, claimFails int
}

func (s *sendNowStore) ReorderQueuedTurns(ctx context.Context, conversationID string, turnIDs []string) error {
	err := s.Store.ReorderQueuedTurns(ctx, conversationID, turnIDs)
	if s.moved != nil {
		s.moved()
	}
	return err
}

func (s *sendNowStore) ReleaseConversationQueue(ctx context.Context, conversationID string) error {
	if s.releaseFails > 0 {
		s.releaseFails--
		return errors.New("database is locked")
	}
	return s.Store.ReleaseConversationQueue(ctx, conversationID)
}

func (s *sendNowStore) ClaimQueuedBatch(ctx context.Context, conversationID string, dispatch bool, limit int, now time.Time) ([]domain.QueuedTurn, error) {
	if s.claimFails > 0 {
		s.claimFails--
		return nil, errors.New("database is locked")
	}
	return s.Store.ClaimQueuedBatch(ctx, conversationID, dispatch, limit, now)
}

func TestSendNowKeepsOutAMessageThatArrivesDuringTheMove(t *testing.T) {
	for name, late := range map[string]ports.ChatUserMessage{"automatic": automatic("checks passed"), "typed": typed("and the docs")} {
		t.Run(name, func(t *testing.T) {
			failing := &sendNowStore{}
			h, provider, turns := heldAtAUsageLimit(t, func(st *store.Store) chatsvc.Store { failing.Store = st; return failing }, automatic("main is green"), typed(typedLater))
			arrived := make(chan error, 1)
			failing.moved = func() {
				failing.moved = nil
				go func() {
					_, err := h.svc.Send(context.Background(), testSession, late)
					arrived <- err
				}()
				select {
				case err := <-arrived:
					t.Errorf("a message got in between the move and the start: %v", err)
					arrived <- err
				case <-time.After(150 * time.Millisecond):
				}
			}

			if _, err := h.svc.PromoteQueuedTurn(context.Background(), testSession, turns[1]); err != nil {
				t.Fatalf("send the typed message now: %v", err)
			}
			if err := <-arrived; err != nil {
				t.Fatalf("send the late message: %v", err)
			}
			if sent := provider.sentTexts(); len(sent) != 2 {
				t.Fatalf("the agent is sent %q, want one more turn", sent)
			}
			assertOneTurn(t, provider.sentTexts()[1], typedLater, "main is green")
			endTurn(t, h, provider, 2)
			h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(provider.sentTexts()) == 3 })
			if sent := provider.sentTexts(); sent[2] != late.Text {
				t.Fatalf("then came %q, want the late message", sent[2])
			}
		})
	}
}

// The move is stored before the queue starts. A start that fails leaves the message first, and a second click sends it.
func TestSendNowThatFailsAfterTheMoveCanBeRepeated(t *testing.T) {
	for name, failing := range map[string]*sendNowStore{"the release": {releaseFails: 1}, "the start": {claimFails: 1}} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h, provider, turns := heldAtAUsageLimit(t, func(st *store.Store) chatsvc.Store { failing.Store = st; return failing }, automatic("main is green"), typed(typedLater))

			if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, turns[1]); err == nil {
				t.Fatal("send now succeeded, want the failure")
			}
			if order := h.queueOrder(t); !slices.Equal(order, []string{turns[1], turns[0]}) {
				t.Fatalf("queue = %v, want the typed message first", order)
			}
			assertTurnStaysQueued(t, h, typedLater)
			assertTurnStaysQueued(t, h, "main is green")
			assertStoredHold(t, h, name == "the release")
			if held, err := h.st.ConversationQueueHeldByFailedTurn(ctx, h.ctrl.ConversationID()); err != nil || !held {
				t.Fatalf("held by the failed turn = %v, %v", held, err)
			}
			// A message nobody typed that comes now waits with them. Only the user starts the queue.
			if late, err := h.svc.Send(ctx, testSession, automatic("checks passed")); err != nil || late.State != domain.TurnStateQueued {
				t.Fatalf("late automatic message = %s, %v", late.State, err)
			}
			assertTurnStaysQueued(t, h, typedLater)
			if sent := provider.sentTexts(); len(sent) != 1 {
				t.Fatalf("the agent is sent %q, want nothing before the user asks again", sent)
			}

			if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, turns[1]); err != nil {
				t.Fatalf("second click: %v", err)
			}
			if sent := provider.sentTexts(); len(sent) != 2 {
				t.Fatalf("the agent is sent %q, want one more turn", sent)
			}
			assertOneTurn(t, provider.sentTexts()[1], typedLater, "main is green", "checks passed")
		})
	}
}

// What the agent refuses fails together, as for any turn. In an Orchestrator V2 the typed message goes alone, so the
// automatic one waits on. Nothing is sent again by itself.
func TestSendNowThatTheAgentRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		v2   bool
		then domain.TurnState
	}{"one turn": {then: domain.TurnStateFailed}, "an Orchestrator V2": {v2: true, then: domain.TurnStateQueued}} {
		t.Run(name, func(t *testing.T) {
			h, provider, turns := heldBehindAFailedTurn(t, automatic("main is green"), typed(typedLater))
			h.v2.Store(tc.v2)
			provider.fakeConversation.mu.Lock()
			provider.sendErr = errors.New("provider unavailable")
			provider.fakeConversation.mu.Unlock()

			if _, err := h.svc.PromoteQueuedTurn(context.Background(), testSession, turns[1]); err == nil {
				t.Fatal("send now succeeded, want the refusal")
			}
			provider.fakeConversation.mu.Lock()
			provider.sendErr = nil
			provider.fakeConversation.mu.Unlock()
			time.Sleep(200 * time.Millisecond)
			states := turnStateByText(t, h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return true }))
			if states[typedLater] != domain.TurnStateFailed || states["main is green"] != tc.then {
				t.Fatalf("states = %v, want the typed message failed and the automatic one %s", states, tc.then)
			}
			if sent := provider.sentTexts(); len(sent) != 1 {
				t.Fatalf("the agent is sent %q, want nothing by itself", sent)
			}
		})
	}
}

// Other windows read the chat again on a session_updated event that names it. A new order alone sends none, as after a
// drag, so the start of the message has to.
func TestSendNowTellsOtherWindows(t *testing.T) {
	ctx := context.Background()
	h, _, turns := heldBehindAFailedTurn(t, automatic("main is green"), typed(typedLater))
	h.v2.Store(true)
	before, err := h.st.LatestSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, order := range [][]string{{turns[1], turns[0]}, turns} {
		if err := h.svc.ReorderQueuedTurns(ctx, testSession, order); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := h.st.LatestSeq(ctx); err != nil || after != before {
		t.Fatalf("a drag moved the event log from %d to %d, %v", before, after, err)
	}
	if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, turns[1]); err != nil {
		t.Fatalf("send the typed message now: %v", err)
	}
	events, err := h.st.EventsAfter(ctx, before, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e cdc.Event) bool {
		return e.Type == cdc.EventSessionUpdated && e.SessionID == string(testSession) && strings.Contains(string(e.Payload), h.ctrl.ConversationID())
	}) {
		t.Fatalf("events = %+v, want one that names the chat", events)
	}
}
