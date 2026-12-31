package acp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// hostLink is the service's connection to a chat's host. A test can lose what
// either side sends on it, as a service that ends at that moment does.
type hostLink struct {
	mu         sync.Mutex
	losePrompt bool
	loseOutput bool
	oldHost    bool // the host is from before it fenced a replaced service
	prompts    int
	owner      string
	output     bytes.Buffer
	// states is what the host reported to each service that connected.
	states []persistenthost.ACPState
}

func linkHost(chat *hostedChat) *hostLink {
	link := &hostLink{}
	chat.connect = func(ctx context.Context, cfg persistenthost.Config) (*persistenthost.Transport, error) {
		transport, err := persistenthost.ConnectOrStart(ctx, cfg)
		if err != nil {
			return nil, err
		}
		link.mu.Lock()
		defer link.mu.Unlock()
		link.owner = cfg.OwnershipFingerprint
		if link.oldHost && transport.ACPState != nil {
			transport.ACPState.FencesReplacedController, transport.ACPState.AwaitsFirstPrompt = false, false
		}
		if transport.Reconnected {
			link.states = append(link.states, *transport.ACPState)
		}
		transport.Stdin = &linkedStdin{transport.Stdin, link}
		transport.Stdout = &linkedStdout{transport.Stdout, link}
		return transport, nil
	}
	return link
}

func (l *hostLink) set(losePrompt, loseOutput bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.losePrompt, l.loseOutput = losePrompt, loseOutput
}

func (l *hostLink) lostPrompts() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.prompts
}

func (l *hostLink) lostOutput() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.output.String()
}

// reported is what the host said to the last service that connected.
func (l *hostLink) reported() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	state := l.states[len(l.states)-1]
	switch {
	case state.ActivePrompt:
		return "running"
	case state.PendingResultEventID != "":
		return "result kept"
	}
	return "idle"
}

type linkedStdin struct {
	io.WriteCloser
	link *hostLink
}

func (s *linkedStdin) Write(p []byte) (int, error) {
	s.link.mu.Lock()
	lose := s.link.losePrompt && bytes.Contains(p, []byte(`"session/prompt"`)) && !bytes.Contains(p, []byte(persistenthost.ACPSteerPromptMetaKey))
	if lose {
		s.link.prompts++
	}
	s.link.mu.Unlock()
	if lose {
		return len(p), nil
	}
	return s.WriteCloser.Write(p)
}

func (s *linkedStdin) CloseWrite() error {
	return s.WriteCloser.(interface{ CloseWrite() error }).CloseWrite()
}

type linkedStdout struct {
	io.Reader
	link *hostLink
}

func (s *linkedStdout) Read(p []byte) (int, error) {
	for {
		n, err := s.Reader.Read(p)
		s.link.mu.Lock()
		lose := s.link.loseOutput
		if lose {
			s.link.output.Write(p[:n])
		}
		s.link.mu.Unlock()
		if !lose || err != nil {
			return n, err
		}
	}
}

func (h *hostedChat) turns() []domain.ConversationTurn {
	h.t.Helper()
	conversation, err := h.st.ConversationForSession(context.Background(), h.session)
	if err != nil {
		h.t.Fatal(err)
	}
	snapshot, err := h.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return snapshot.Turns
}

func (h *hostedChat) waitForTurns(want ...domain.TurnState) {
	h.t.Helper()
	eventually(h.t, fmt.Sprintf("the turns never became %v", want), func() bool {
		return slices.EqualFunc(h.turns(), want, func(turn domain.ConversationTurn, state domain.TurnState) bool { return turn.State == state })
	})
}

func (h *hostedChat) say(id string) {
	h.t.Helper()
	if _, err := h.svc.Send(h.t.Context(), h.session, ports.ChatUserMessage{
		Text: "message " + id, ClientMessageID: id, Origin: domain.MessageOriginHuman,
	}); err != nil {
		h.t.Fatal(err)
	}
}

// newPromptOnItsWay is a chat whose service stopped after it had stored a turn as
// running and before the host had its prompt.
func newPromptOnItsWay(t *testing.T) (*hostedChat, *hostLink) {
	t.Helper()
	chat := newHostedChat(t)
	chat.hostGone = func(id domain.SessionID) bool { return persistenthost.Gone(chat.folder, string(id)) }
	link := linkHost(chat)
	chat.stop()
	chat.start()
	chat.loseMessage(link)
	return chat, link
}

// The host never got the prompt, so nothing would end its turn: the chat has to
// start again and take the next message.
func TestChatStartsAgainAfterAStopWithAPromptOnItsWay(t *testing.T) {
	chat, link := newPromptOnItsWay(t)
	chat.start()
	if got := link.reported(); got != "idle" {
		t.Fatalf("the host reported %s, want idle", got)
	}
	chat.waitForTurns(domain.TurnStateFailed)
	if got := chat.turns()[0].ErrorMessage; got != errTurnNotOnHost.Error() {
		t.Fatalf("the turn failed with %q", got)
	}
	if got := len(chat.prompts()); got != 0 {
		t.Fatalf("the agent got %d prompts, want none: nothing is sent again by itself", got)
	}
	chat.say("next")
	chat.waitForPrompt(1)
	chat.endTurn()
	chat.waitForTurns(domain.TurnStateFailed, domain.TurnStateCompleted)
}

// An app update leaves the agent's host running. One from before the update may still
// give the agent the message of the last service, so its idle does not end the turn.
func TestAnOlderHostDoesNotEndATurnItMayStillGet(t *testing.T) {
	for name, stopWithAPromptOnItsWay := range map[string]func(t *testing.T) (*hostedChat, *hostLink){
		"a message": newPromptOnItsWay,
		"the first message of an agent that takes its instructions with it": func(t *testing.T) (*hostedChat, *hostLink) {
			chat, link := newInstructedChat(t)
			chat.loseMessage(link)
			return chat, link
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat, link := stopWithAPromptOnItsWay(t)
			link.oldHost = true
			for range 2 {
				if err := chat.tryStart(); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
					t.Fatalf("Start = %v, want it refused", err)
				}
				if got := link.reported(); got != "idle" {
					t.Fatalf("the host reported %s, want idle", got)
				}
				chat.stop()
				chat.waitForTurns(domain.TurnStateRunning)
			}
			if got := len(chat.prompts()); got != 0 {
				t.Fatalf("the agent got %d prompts, want none", got)
			}
		})
	}
}

// A turn the agent has is never taken for one that did not arrive.
func TestATurnTheAgentHasOutlivesAStop(t *testing.T) {
	finish := func(chat *hostedChat, _ *hostLink) { chat.endTurn() }
	for name, test := range map[string]struct {
		before   func(chat *hostedChat, link *hostLink)
		stopped  func(chat *hostedChat, link *hostLink)
		reported string
		after    func(chat *hostedChat, link *hostLink)
	}{
		"the agent is still at it": {reported: "running", after: finish},
		"the agent finished while no service ran": {
			stopped: func(chat *hostedChat, _ *hostLink) {
				chat.endTurn()
				time.Sleep(200 * time.Millisecond) // the host reads the answer
			},
			reported: "result kept",
		},
		"the service had the answer and did not store it": {
			before: func(chat *hostedChat, link *hostLink) {
				link.set(false, true)
				chat.endTurn()
				eventually(chat.t, "the service never got the answer", func() bool { return strings.Contains(link.lostOutput(), "end_turn") })
			},
			reported: "result kept",
		},
		"the agent asks for permission": {
			before: func(chat *hostedChat, _ *hostLink) {
				chat.write(map[string]any{"id": "ask-1", "method": "session/request_permission", "params": map[string]any{
					"sessionId": "provider-session",
					"toolCall":  map[string]any{"toolCallId": "call-1", "title": "Run checks", "kind": "execute"},
					"options":   []map[string]any{{"optionId": "yes", "name": "Allow", "kind": "allow_once"}},
				}})
				eventually(chat.t, "the permission was never asked for", func() bool { return chat.record().Activity.State == domain.ActivityWaitingInput })
			},
			reported: "running", after: finish,
		},
		"the agent asks a question": {
			before: func(chat *hostedChat, _ *hostLink) {
				chat.write(map[string]any{"id": "ask-1", "method": "elicitation/create", "params": map[string]any{
					"sessionId": "provider-session", "mode": "form", "message": "Which branch?",
					"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				}})
				eventually(chat.t, "the question was never asked", func() bool { return chat.record().Activity.State == domain.ActivityWaitingInput })
			},
			reported: "running", after: finish,
		},
		"a second stop comes while the next service connects": {
			stopped: func(chat *hostedChat, link *hostLink) {
				link.set(false, true)
				chat.start()
				chat.stop()
			},
			reported: "running", after: finish,
		},
		"a second stop comes after the agent finished": {
			stopped: func(chat *hostedChat, link *hostLink) {
				chat.endTurn()
				time.Sleep(200 * time.Millisecond)
				link.set(false, true)
				chat.start()
				chat.stop()
			},
			reported: "result kept",
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newHostedTurn(t)
			link := linkHost(chat)
			chat.stop()
			chat.start()
			if test.before != nil {
				test.before(chat, link)
			}
			chat.stop()
			if test.stopped != nil {
				test.stopped(chat, link)
			}
			link.set(false, false)
			chat.start()
			if got := link.reported(); got != test.reported {
				t.Fatalf("the host reported %q, want %q", got, test.reported)
			}
			if test.after != nil {
				time.Sleep(100 * time.Millisecond)
				chat.waitForTurns(domain.TurnStateRunning)
				test.after(chat, link)
			}
			chat.waitForTurns(domain.TurnStateCompleted)
			if got := len(chat.prompts()); got != 1 {
				t.Fatalf("the agent got %d prompts, want one", got)
			}
		})
	}
}

// The agent had a turn, and it and its host are gone. A service that started the
// next host and ended before it settled the turn leaves a host that never had it.
// The turn did run, so it must not read as a message that never arrived.
func TestATurnOfAnEarlierHostDoesNotReadAsUndelivered(t *testing.T) {
	chat := newHostedTurn(t)
	link := linkHost(chat)
	chat.stop()
	chat.start()
	chat.stop()
	chat.killAgent()
	service := New(chat.config, slog.New(slog.DiscardHandler))
	service.connectHost = func(ctx context.Context, cfg persistenthost.Config) (*persistenthost.Transport, error) {
		cfg.OwnershipFingerprint = link.owner
		return persistenthost.ConnectOrStart(ctx, cfg)
	}
	next, err := service.Resume(t.Context(), ports.ChatResumeConfig{
		SessionID: chat.session, DataDir: chat.folder, WorkspacePath: chat.folder, ProviderConversationID: "provider-session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	chat.start()
	if got := link.reported(); got != "idle" {
		t.Fatalf("the host reported %s, want idle", got)
	}
	chat.waitForTurns(domain.TurnStateFailed)
	if got := chat.turns()[0].ErrorMessage; got != "controller ended before the turn completed" {
		t.Fatalf("the turn failed with %q", got)
	}
	chat.expectAnswer("after the start", domain.TurnStateFailed, "The build", false)
}

// Stopping again before the end of the turn is stored only means that the next
// start ends it.
func TestAPromptOnItsWaySurvivesMoreStops(t *testing.T) {
	chat, _ := newPromptOnItsWay(t)
	for range 3 {
		chat.start()
		chat.stop()
	}
	chat.start()
	chat.waitForTurns(domain.TurnStateFailed)
	chat.say("next")
	chat.waitForPrompt(1)
}

// A steered turn has several prompts at the host. It goes on until the last one ends.
func TestASteeredTurnOutlivesAStop(t *testing.T) {
	for name, test := range map[string]struct {
		taken    bool // the agent ended its first prompt to go on with the steer
		finished bool // it ended the steer's prompt while no service ran
		reported string
	}{
		"before the agent took the steer":             {reported: "running"},
		"while the agent works on the steer":          {taken: true, reported: "running"},
		"and the agent finished while no service ran": {taken: true, finished: true, reported: "result kept"},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newHostedTurn(t, func(chat *hostedChat) {
				chat.config.SteerPrompt = &SteerPrompt{Supported: func(acpsdk.InitializeResponse) bool { return true }}
			})
			link := linkHost(chat)
			chat.stop()
			chat.start()
			steered := make(chan error, 1)
			go func() {
				_, err := chat.svc.Steer(context.Background(), chat.session, ports.ChatUserMessage{
					Text: "Only the unit tests.", ClientMessageID: "steered", Origin: domain.MessageOriginHuman,
				})
				steered <- err
			}()
			chat.waitForPrompt(2)
			if test.taken {
				chat.answerPrompt(1)
				if err := <-steered; err != nil {
					t.Fatal(err)
				}
			}
			chat.stop()
			if !test.taken {
				<-steered
			}
			if test.finished {
				chat.answerPrompt(2)
				time.Sleep(200 * time.Millisecond) // the host reads the answer
			}
			chat.start()
			if got := link.reported(); got != test.reported {
				t.Fatalf("the host reported %q, want %q", got, test.reported)
			}
			if !test.finished {
				time.Sleep(100 * time.Millisecond)
				chat.waitForTurns(domain.TurnStateRunning)
				if !test.taken {
					chat.answerPrompt(1)
				}
				chat.answerPrompt(2)
			}
			chat.waitForTurns(domain.TurnStateCompleted)
		})
	}
}

func (h *hostedChat) answerPrompt(nth int) {
	h.t.Helper()
	h.write(map[string]any{"id": h.prompts()[nth-1], "result": map[string]any{"stopReason": "end_turn"}})
}

// A reviewer has an agent and a host of its own, and starts again the same way.
func TestReviewerStartsAgainAfterAStopWithAPromptOnItsWay(t *testing.T) {
	chat := newWorkerToReview(t)
	now := time.Now().UTC()
	if err := chat.st.UpsertReview(t.Context(), domain.Review{
		ID: testReview, SessionID: chat.session, ProjectID: testReviewProject, Harness: domain.ReviewerHarness(chat.config.Harness),
		InterfaceMode: domain.ReviewerInterfaceChat, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	link := linkHost(chat.hostedChat)
	chat.stop()
	chat.start()
	chat.startReviewer()
	link.set(true, false)
	if _, err := chat.svc.SendForOwner(t.Context(), chat.owner(), ports.ChatUserMessage{
		Text: "Review the change.", ClientMessageID: "review-asked", Origin: domain.MessageOriginDaemon,
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the service never sent the prompt", func() bool { return link.lostPrompts() == 1 })
	chat.stop()
	link.set(false, false)
	chat.start()
	chat.startReviewer()
	chat.waitForReview("the reviewer's turn never ended", domain.TurnStateFailed, "", "")
	chat.expectAnswer("its worker", domain.TurnStateRunning, "The build", true)
}
