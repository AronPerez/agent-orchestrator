package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const standingText = "Always answer in English."

// instructed reports, for each prompt the agent got, whether it brought the standing
// instructions.
func (h *hostedChat) instructed() (brought []bool) {
	h.t.Helper()
	inbox, err := os.ReadFile(filepath.Join(h.agent, "inbox"))
	if err != nil {
		h.t.Fatal(err)
	}
	for line := range bytes.Lines(inbox) {
		var call struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &call) == nil && call.Method == acpsdk.AgentMethodSessionPrompt {
			brought = append(brought, strings.Contains(string(call.Params), standingText))
		}
	}
	return brought
}

// newInstructedChat is a chat whose agent has a new session on its host and takes its
// standing instructions with the first message.
func newInstructedChat(t *testing.T) (*hostedChat, *hostLink) {
	t.Helper()
	chat := newHostedChat(t)
	chat.config.SessionPreamble = func(LaunchConfig) []acpsdk.ContentBlock {
		return []acpsdk.ContentBlock{acpsdk.TextBlock(standingText)}
	}
	chat.config.Probe = func(context.Context) error { return nil }
	link := linkHost(chat)
	chat.stop()
	if err := persistenthost.Shutdown(t.Context(), chat.folder, string(chat.session)); err != nil {
		t.Fatal(err)
	}
	chat.newSession = true
	chat.start()
	return chat, link
}

// loseMessage stops the service after it had stored a turn as running and before the
// host had its prompt.
func (h *hostedChat) loseMessage(link *hostLink) {
	h.t.Helper()
	link.set(true, false)
	h.say("lost")
	eventually(h.t, "the service never sent the prompt", func() bool { return link.lostPrompts() == 1 })
	h.stop()
	link.set(false, false)
}

// An agent that takes its standing instructions with the first message has to get them
// with the first one that arrives, and only with that one.
func TestStandingInstructionsComeWithTheFirstMessageThatArrives(t *testing.T) {
	for name, tc := range map[string]struct {
		arrived  int // messages the agent answers before one is lost
		restarts int // more restarts after the lost one
		reopen   bool
		want     []bool
	}{
		"first message lost, then the chat reopened":       {reopen: true, want: []bool{true, false}},
		"later message lost, then the chat reopened":       {arrived: 1, reopen: true, want: []bool{true, false, false}},
		"the first message was lost":                       {want: []bool{true, false}},
		"the first message was lost, then more restarts":   {restarts: 2, want: []bool{true, false}},
		"a later message was lost":                         {arrived: 1, want: []bool{true, false, false}},
		"a later message was lost, and then more restarts": {arrived: 2, restarts: 1, want: []bool{true, false, false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			chat, link := newInstructedChat(t)
			sent := 0
			deliver := func() {
				t.Helper()
				sent++
				chat.say("delivered-" + strconv.Itoa(sent))
				chat.waitForPrompt(sent)
				chat.answerPrompt(sent)
				eventually(t, "the turn never ended", func() bool {
					turns := chat.turns()
					return turns[len(turns)-1].State.Terminal()
				})
			}
			for range tc.arrived {
				deliver()
			}
			chat.loseMessage(link)
			chat.start()
			eventually(t, "the lost turn never ended", func() bool {
				turns := chat.turns()
				return turns[len(turns)-1].State == domain.TurnStateFailed
			})
			if tc.reopen {
				chat.stop()
				if err := persistenthost.Shutdown(t.Context(), chat.folder, string(chat.session)); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(chat.agent, "outbox")); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				chat.start()
			}
			for range tc.restarts {
				chat.stop()
				chat.start()
			}
			deliver()
			deliver()
			if got := chat.instructed(); !slices.Equal(got, tc.want) {
				t.Fatalf("the messages brought the instructions: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFirstPromptLossStaysOutOfChatEventJSON(t *testing.T) {
	event := ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, TurnState: domain.TurnStateFailed}
	before, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	event.FirstPromptNotReceived = true
	after, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || bytes.Contains(after, []byte("FirstPromptNotReceived")) {
		t.Fatal("first prompt delivery state leaked into the event")
	}
}
