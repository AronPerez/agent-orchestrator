package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// ask sends the user's message that starts a turn.
func (c *turnlessChat) ask() {
	c.t.Helper()
	if _, err := c.svc.Send(c.t.Context(), c.session, ports.ChatUserMessage{
		Text: "Run the checks.", ClientMessageID: "asked", Origin: domain.MessageOriginHuman,
	}); err != nil {
		c.t.Fatal(err)
	}
}

// answer reads the one turn's state and the agent's message in it.
func (c *turnlessChat) answer() (domain.TurnState, domain.ConversationMessage) {
	c.t.Helper()
	conversation, err := c.st.ConversationForSession(context.Background(), c.session)
	if err != nil {
		c.t.Fatal(err)
	}
	snapshot, err := c.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(snapshot.Turns) != 1 {
		c.t.Fatalf("turns = %+v, want one", snapshot.Turns)
	}
	var answer domain.ConversationMessage
	for _, message := range snapshot.Messages {
		if message.Role != domain.MessageRoleAssistant {
			continue
		}
		if answer.ID != "" || message.TurnID != snapshot.Turns[0].ID {
			c.t.Fatalf("messages = %+v, want one of the agent's, in the turn", snapshot.Messages)
		}
		answer = message
	}
	return snapshot.Turns[0].State, answer
}

func (c *turnlessChat) expectAnswer(when string, state domain.TurnState, text string, open bool) domain.ConversationMessage {
	c.t.Helper()
	gotState, got := c.answer()
	if gotState != state || got.Text != text || got.Streaming != open {
		c.t.Fatalf("%s the turn is %s with %q, open %v; want %s with %q, open %v",
			when, gotState, got.Text, got.Streaming, state, text, open)
	}
	return got
}

// newHostedTurn is a turn on a real host process whose agent is in the middle of
// a message. options change the chat before its turn starts.
func newHostedTurn(t *testing.T, options ...func(*hostedChat)) *hostedChat {
	t.Helper()
	chat := newHostedChat(t)
	for _, option := range options {
		option(chat)
	}
	chat.hostGone = func(id domain.SessionID) bool { return persistenthost.Gone(chat.folder, string(id)) }
	chat.stop()
	chat.start()
	chat.ask()
	chat.waitForPrompt(1)
	chat.writeUpdate(namedText("message-1", "The build"))
	chat.waitForAnswer("The build", true)
	return chat
}

func (h *hostedChat) waitForAnswer(text string, open bool) {
	h.t.Helper()
	eventually(h.t, "the message never became "+strconv.Quote(text), func() bool {
		_, got := h.answer()
		return got.Text == text && got.Streaming == open
	})
}

// killAgent ends the agent process as a crash does, and gives the next one a
// folder of its own.
func (h *hostedChat) killAgent() {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.agent, "pid"))
	if err != nil {
		h.t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		h.t.Fatal(err)
	}
	agent, err := os.FindProcess(pid)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := agent.Kill(); err != nil {
		h.t.Fatal(err)
	}
	h.agent = h.t.TempDir()
	eventually(h.t, "the host outlived its agent", func() bool { return h.hostGone(h.session) })
}

// prompts returns the requests of the prompts the agent was sent.
func (h *hostedChat) prompts() []json.RawMessage {
	return h.requestIDs(acpsdk.AgentMethodSessionPrompt)
}

func (h *hostedChat) requestIDs(method string) (ids []json.RawMessage) {
	h.t.Helper()
	inbox, err := os.ReadFile(filepath.Join(h.agent, "inbox"))
	if err != nil {
		h.t.Fatal(err)
	}
	for line := range bytes.Lines(inbox) {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(line, &call) == nil && call.Method == method {
			ids = append(ids, call.ID)
		}
	}
	return ids
}

// waitForPrompt waits until the agent has its nth prompt. The service sends a
// prompt in the background, and the host keeps what the agent writes for the
// next service only from the prompt on: an answer may not start before it.
func (h *hostedChat) waitForPrompt(nth int) {
	h.t.Helper()
	eventually(h.t, "the agent never got prompt "+strconv.Itoa(nth), func() bool { return len(h.prompts()) == nth })
}

func (h *hostedChat) endTurn() {
	h.t.Helper()
	prompts := h.prompts()
	if len(prompts) == 0 {
		h.t.Fatal("the agent got no prompt")
	}
	h.write(map[string]any{"id": prompts[0], "result": map[string]any{"stopReason": "end_turn"}})
}

// Nobody will finish the message an agent was at when its process ended.
func TestMessageOfATurnIsFinishedOnceItsAgentIsGone(t *testing.T) {
	for name, lose := range map[string]func(chat *hostedChat){
		"while the service runs": func(chat *hostedChat) {
			chat.killAgent()
			chat.waitForAnswer("The build", false)
			chat.stop()
		},
		"while the service is stopped": func(chat *hostedChat) {
			chat.stop()
			chat.killAgent()
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newHostedTurn(t)
			lose(chat)
			chat.start()
			first := chat.expectAnswer("after a restart", domain.TurnStateFailed, "The build", false)
			chat.stop()
			chat.start()
			if later := chat.expectAnswer("after a later restart", domain.TurnStateFailed, "The build", false); later.Revision != first.Revision || !later.UpdatedAt.Equal(first.UpdatedAt) {
				t.Fatalf("a later restart changed the message from %+v to %+v", first, later)
			}
		})
	}
}

// The agent outlives a restart of the service and goes on with its message.
func TestMessageOfATurnStaysOpenWhileItsAgentWrites(t *testing.T) {
	chat := newHostedTurn(t)
	for _, more := range []string{" passed", ", and the tests"} {
		_, before := chat.answer()
		chat.stop()
		chat.expectAnswer("with the service stopped", domain.TurnStateRunning, before.Text, true)
		chat.start()
		chat.expectAnswer("after a restart", domain.TurnStateRunning, before.Text, true)
		chat.writeUpdate(namedText("message-1", more))
		chat.waitForAnswer(before.Text+more, true)
	}
	chat.endTurn()
	eventually(t, "the turn never ended", func() bool {
		state, _ := chat.answer()
		return state != domain.TurnStateRunning
	})
	chat.expectAnswer("once the turn ended", domain.TurnStateCompleted, "The build passed, and the tests", false)
}

// A new agent process sends its saved text again in pieces, under the ids it had.
// What it sent is then the stored text, never an addition to it.
func TestNewAgentSendingATurnsMessageAgainDoesNotRepeatIt(t *testing.T) {
	asked := acpsdk.UpdateUserMessageText("Run the checks.")
	for name, tc := range map[string]struct {
		saved []acpsdk.SessionUpdate
		want  string
	}{
		"nothing": {want: "The build passed."},
		"whole": {
			saved: []acpsdk.SessionUpdate{namedText("message-1", "The build"), namedText("message-1", " passed.")},
			want:  "The build passed.",
		},
		"a part": {
			saved: []acpsdk.SessionUpdate{namedText("message-1", "The"), namedText("message-1", " build")},
			want:  "The build",
		},
		"more than was stored": {
			saved: []acpsdk.SessionUpdate{namedText("message-1", "The build passed."), namedText("message-1", " So did the tests.")},
			want:  "The build passed. So did the tests.",
		},
	} {
		for _, prompt := range []bool{false, true} {
			t.Run(name+", with the prompt "+strconv.FormatBool(prompt), func(t *testing.T) {
				testTurnlessChat(t, func(t *testing.T) {
					chat := newTurnlessChat(t, Config{})
					chat.ask()
					synctest.Wait()
					chat.update(namedText("message-1", "The build"))
					chat.update(namedText("message-1", " passed."))
					saved := tc.saved
					if prompt {
						saved = slices.Concat([]acpsdk.SessionUpdate{asked}, saved)
					}
					for _, when := range []string{"after the first new agent", "after a later one"} {
						chat.stop()
						chat.startNewAgent(saved...)
						chat.expectAnswer(when, domain.TurnStateFailed, tc.want, false)
					}
				})
			})
		}
	}
}
