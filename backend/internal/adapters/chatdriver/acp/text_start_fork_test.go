package acp

import (
	"bytes"
	"context"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func subagentText(id, text string) acpsdk.SessionUpdate {
	update := namedText(id, text)
	update.AgentMessageChunk.Meta = map[string]any{"claudeCode": map[string]any{"parentToolUseId": "agent-1"}}
	return update
}

// written reads what the agent wrote, in order. An item outside the turn starts with
// "alone: ", and one that can still grow ends in "...".
func (h *hostedChat) written() (texts []string) {
	h.t.Helper()
	messages, activities := h.snapshot()
	add := func(turn, text string, open bool) {
		if turn == "" {
			text = "alone: " + text
		}
		if open {
			text += "..."
		}
		texts = append(texts, text)
	}
	for _, message := range messages {
		if message.Role == domain.MessageRoleAssistant {
			add(message.TurnID, message.Text, message.Streaming)
		}
	}
	for _, activity := range activities {
		add(activity.TurnID, activity.StreamedText, activity.Status == domain.ActivityStatusRunning)
	}
	return texts
}

func (h *hostedChat) waitForText(when string, want ...string) {
	h.t.Helper()
	var got []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got = h.written(); slices.Equal(got, want) {
			return
		}
	}
	h.t.Fatalf("%s the agent's text is %q, want %q", when, got, want)
}

func eachText(t *testing.T, test func(t *testing.T, piece func(id, text string) acpsdk.SessionUpdate)) {
	for name, piece := range map[string]func(id, text string) acpsdk.SessionUpdate{
		"message": namedText, "reasoning": namedThought, "subagent message": subagentText,
	} {
		t.Run(name, func(t *testing.T) { test(t, piece) })
	}
}

// An agent that is writing on its own goes on with the same text when a message
// arrives. The turn's end used to replace the text with the part written since.
func TestTextBegunBeforeATurnKeepsItsStart(t *testing.T) {
	eachText(t, func(t *testing.T, piece func(id, text string) acpsdk.SessionUpdate) {
		for _, restarts := range []int{0, 1, 2} {
			t.Run([]string{"no restart", "a restart", "two restarts"}[restarts], func(t *testing.T) {
				chat := newHostedChat(t)
				chat.stop()
				chat.start()
				chat.writeUpdate(piece("text-1", "Background"))
				chat.waitForText("before the message", "alone: Background...")
				chat.ask()
				chat.waitForPrompt(1)
				chat.writeUpdate(piece("text-1", " task"))
				chat.waitForText("in the turn", "alone: Background task...")
				for range restarts {
					chat.stop()
					chat.start()
				}
				chat.writeUpdate(piece("text-1", " finished."))
				chat.waitForText("later in the turn", "alone: Background task finished....")
				chat.writeUpdate(piece("text-2", "The answer."))
				chat.waitForText("after the next text", "alone: Background task finished.", "The answer....")
				chat.endTurn()
				chat.waitForText("after the turn", "alone: Background task finished.", "The answer.")
			})
		}
	})
}

// heldPrompts keeps every prompt from the agent's host until it is released.
type heldPrompts struct {
	reached chan struct{} // gets a value when the driver, in the turn, sends a prompt
	release func()
	open    chan struct{}
}

func holdPrompts(h *hostedChat) *heldPrompts {
	held := &heldPrompts{reached: make(chan struct{}, 1), open: make(chan struct{})}
	held.release = sync.OnceFunc(func() { close(held.open) })
	h.t.Cleanup(held.release)
	connect := h.connect
	h.connect = func(ctx context.Context, cfg persistenthost.Config) (*persistenthost.Transport, error) {
		transport, err := connect(ctx, cfg)
		if err == nil {
			transport.Stdin = heldPromptWriter{transport.Stdin, held}
		}
		return transport, err
	}
	return held
}

type heldPromptWriter struct {
	io.WriteCloser
	held *heldPrompts
}

func (w heldPromptWriter) Write(frame []byte) (int, error) {
	if bytes.Contains(frame, []byte(`"`+acpsdk.AgentMethodSessionPrompt+`"`)) {
		select {
		case w.held.reached <- struct{}{}:
		default:
		}
		<-w.held.open
	}
	return w.WriteCloser.Write(frame)
}

func (w heldPromptWriter) CloseWrite() error {
	return w.WriteCloser.(interface{ CloseWrite() error }).CloseWrite()
}

// The host repeats a turn's output to the next service only from the moment it had the
// message. What the agent wrote just before is in the store alone, and the pieces after
// it are repeated: none may be added twice.
func TestTextBegunBeforeTheHostHasTheMessageIsStoredOnce(t *testing.T) {
	eachText(t, func(t *testing.T, piece func(id, text string) acpsdk.SessionUpdate) {
		chat := newHostedChat(t)
		chat.stop()
		prompt := holdPrompts(chat)
		chat.start()
		chat.ask()
		select {
		case <-prompt.reached:
		case <-time.After(5 * time.Second):
			t.Fatal("the turn never started")
		}
		chat.writeUpdate(piece("text-1", "Background"))
		chat.waitForText("before the host has the message", "Background...")
		if len(chat.prompts()) != 0 {
			t.Fatal("the host had the message too early for this test")
		}
		prompt.release()
		chat.waitForPrompt(1)
		chat.writeUpdate(piece("text-1", " task"))
		chat.writeUpdate(piece("text-1", " number 7"))
		chat.waitForText("in the turn", "Background task number 7...")
		want := "Background task number 7"
		for _, more := range []string{" has", " finished."} {
			chat.stop()
			chat.start()
			chat.writeUpdate(piece("text-1", more))
			want += more
			chat.waitForText("after a restart", want+"...")
		}
		chat.endTurn()
		chat.waitForText("after the turn", want)
	})
}

// Only a text whose start the driver may lack is marked so. The end of any other
// replaces what is stored, which is what drops a text sent twice.
func TestOnlyATextTheDriverMayHaveMissedIsMarked(t *testing.T) {
	c := &conversation{}
	c.resetTurnItemsLocked()
	mark := func(turn, id string) bool { return c.textMayLackStart(messageCompletedEvent(turn, id, "text")) }

	c.appendItemText(nil, itemMessage, "own", "", "text")
	if mark("turn-1", "own") || c.earlierTextEventID("frame", 0) != "" {
		t.Fatal("a turn this service started has a text marked")
	}
	c.tookOverTurn, c.partialText = true, make(map[string]bool)
	c.appendItemText(nil, itemMessage, "taken over", "", "text")
	if !mark("turn-1", "taken over") {
		t.Fatal("the text of a turn taken over is not marked")
	}
	if mark("turn-1", "a tool") || mark("", "taken over") {
		t.Fatal("something else than a text of the turn is marked")
	}
	if got := c.earlierTextEventID("frame", 2); got != "frame:2" {
		t.Fatalf("earlier identity = %q", got)
	}
	if got := c.earlierTextEventID("", 2); got != "" {
		t.Fatalf("earlier identity without a frame = %q", got)
	}
	c.resetTurnItemsLocked()
	if mark("turn-2", "taken over") || c.earlierTextEventID("frame", 0) != "" {
		t.Fatal("the mark outlives its turn")
	}
}
