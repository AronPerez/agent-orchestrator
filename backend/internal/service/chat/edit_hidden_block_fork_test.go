package chat_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// Worker reports stay on a sent message through an edit, once: the edit starts
// from before the turn that delivered them.
func TestEditingASentMessageKeepsItsHiddenBlock(t *testing.T) {
	const block = "\n\n<ao-worker-reports>\ntests pass\n</ao-worker-reports>"
	h, _, driver := newEditHarness(t, true)
	ctx := context.Background()
	first := completeTurn(t, h, "A", "provider-turn-1")
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Messages) == 2 })
	target := completeTurn(t, h, "fix it"+block, "provider-turn-2")
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Messages) == 4 })

	for i, tc := range []struct {
		name, sent, want string
		plain            bool
	}{
		{name: "typed text only", sent: "fix the parser", want: "fix the parser" + block},
		{name: "edited again, block sent back", sent: "fix the parser first" + block, want: "fix the parser first" + block},
		{name: "edited once more", sent: "then the docs", want: "then the docs" + block},
		// An older desktop shows the block, so text can be typed after it.
		{name: "typed after the block", sent: "docs" + block + " and tests", want: "docs" + block + " and tests" + block},
		{name: "a message that carried nothing", sent: "A again", want: "A again", plain: true},
	} {
		if tc.plain {
			target = first
		}
		request := ports.ChatUserMessage{Text: tc.sent, ClientMessageID: fmt.Sprintf("edit-%d", i), Origin: domain.MessageOriginHuman}
		edited, err := h.svc.EditMessage(ctx, testSession, target, request)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		driver.mu.Lock()
		agent := driver.fresh
		driver.mu.Unlock()
		sent := agent.sentMessages()
		if got := sent[len(sent)-1].Text; got != tc.want {
			t.Fatalf("%s: the agent is sent %q", tc.name, got)
		}
		// A retry of the same request is still the same delivery.
		if again, err := h.svc.EditMessage(ctx, testSession, target, request); err != nil || again.Turn.ID != edited.Turn.ID {
			t.Fatalf("%s: retry = %q, %v, want %q", tc.name, again.Turn.ID, err, edited.Turn.ID)
		}
		agent.emit(
			ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: edited.Turn.ProviderTurnID},
			ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: edited.Turn.ProviderTurnID, TurnState: domain.TurnStateCompleted},
		)
		h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
			turn, ok := turnByID(s, edited.Turn.ID)
			return ok && turn.State.Terminal()
		})
		target = edited.Turn.ID
	}
}

// Messages queued behind a running turn are delivered together, but each keeps
// its own turn and can be edited by itself. The one edited keeps its own block.
func TestEditingABatchedMessageKeepsItsOwnHiddenBlock(t *testing.T) {
	const (
		earlierBlock = "\n\n<ao-worker-reports>\nfirst report\n</ao-worker-reports>"
		laterBlock   = "\n\n<ao-worker-reports>\nsecond report\n</ao-worker-reports>"
	)
	for _, tc := range []struct {
		name, edit, want    string
		nativeFork, earlier bool
		anchor              string
	}{
		{name: "replayed, the later message", edit: "later", want: "typed again" + laterBlock, earlier: true},
		{name: "replayed, the earlier message", edit: "earlier", want: "typed again" + earlierBlock},
		// A native fork for the later message copies through the batch's own
		// turn, so the agent still has what the batch delivered.
		{name: "forked, the later message", edit: "later", want: "typed again" + laterBlock, earlier: true, nativeFork: true, anchor: "provider-turn-3"},
		{name: "forked, the earlier message", edit: "earlier", want: "typed again" + earlierBlock, nativeFork: true, anchor: "provider-turn-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, provider, driver := newEditHarness(t, !tc.nativeFork)
			ctx := context.Background()
			first := completeTurn(t, h, "A", "provider-turn-1")
			// Sent while that turn still ends, the next message would wait in the
			// queue too and go out in one batch with those after it. The controller
			// is busy a little longer than the saved turn runs.
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				turn, ok := turnByID(s, first)
				return ok && turn.State.Terminal() && h.ctrl.State() == ports.ChatControllerReady
			})
			send := func(text, clientID string) {
				t.Helper()
				if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
					Text: text, ClientMessageID: clientID, Origin: domain.MessageOriginHuman,
				}); err != nil {
					t.Fatalf("send %q: %v", clientID, err)
				}
			}
			send("running", "running")
			h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-2"})
			send("do one"+earlierBlock, "earlier")
			send("do two"+laterBlock, "later")
			h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted,
				ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateCompleted})
			h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(h.conv.sentMessages()) == 3 })
			h.conv.emit(
				ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-3"},
				ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-3", TurnState: domain.TurnStateCompleted},
			)
			turns := map[string]string{}
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				for _, message := range s.Messages {
					turns[message.ClientMessageID] = message.TurnID
				}
				for _, id := range []string{"earlier", "later"} {
					turn, err := h.st.TurnByID(ctx, turns[id])
					if err != nil || !turn.State.Terminal() {
						return false
					}
				}
				return true
			})
			// The snapshot just checked can be from before both turns ended, and an
			// edit is refused while the controller is still busy with the last one.
			settled := h.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
				return h.ctrl.State() == ports.ChatControllerReady
			})
			if turns["earlier"] == turns["later"] {
				t.Fatalf("the batched messages share turn %q", turns["later"])
			}
			// The apps offer Edit on turns the snapshot lists, so only on the
			// first message of a batch. The service takes either turn.
			if _, listed := turnByID(settled, turns["later"]); listed {
				t.Fatal("the snapshot lists the later message's turn")
			}
			if _, listed := turnByID(settled, turns["earlier"]); !listed {
				t.Fatal("the snapshot does not list the earlier message's turn")
			}

			// What the phone sends: the typed text alone.
			edited, err := h.svc.EditMessage(ctx, testSession, turns[tc.edit], ports.ChatUserMessage{
				Text: "typed again", ClientMessageID: "edit", Origin: domain.MessageOriginHuman,
			})
			if err != nil {
				t.Fatal(err)
			}
			driver.mu.Lock()
			agent := driver.fresh
			if tc.nativeFork {
				agent = driver.resumed["thread-forked"]
			}
			driver.mu.Unlock()
			sent := agent.sentMessages()
			if got := sent[len(sent)-1].Text; got != tc.want {
				t.Fatalf("the agent is sent %q", got)
			}
			provider.mu.Lock()
			anchors := provider.forkAnchors
			provider.mu.Unlock()
			if tc.nativeFork && (len(anchors) != 1 || anchors[0] == nil || *anchors[0] != tc.anchor) {
				t.Fatalf("fork anchors = %v, want %q", anchors, tc.anchor)
			}
			snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				_, ok := turnByID(s, edited.Turn.ID)
				return ok
			})
			visible := map[string]bool{}
			for _, message := range snapshot.Messages {
				visible[message.ClientMessageID] = true
			}
			if visible["earlier"] != tc.earlier || visible["later"] {
				t.Fatalf("on the new branch: earlier=%v later=%v", visible["earlier"], visible["later"])
			}
		})
	}
}
