package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// answeringChat is a chat agent that keeps what it is sent.
type answeringChat struct {
	refusingDriver
	mu   sync.Mutex
	sent []string
}

func (c *answeringChat) Driver(domain.AgentHarness) (ports.ChatDriver, error) { return c, nil }

func (c *answeringChat) Start(context.Context, ports.ChatStartConfig) (ports.ChatConversation, error) {
	return &answeringConversation{chat: c, events: make(chan ports.ChatEvent)}, nil
}

func (c *answeringChat) Resume(ctx context.Context, _ ports.ChatResumeConfig) (ports.ChatConversation, error) {
	return c.Start(ctx, ports.ChatStartConfig{})
}

func (c *answeringChat) messages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...)
}

type answeringConversation struct {
	chat   *answeringChat
	events chan ports.ChatEvent
	once   sync.Once
}

func (*answeringConversation) ProviderConversationID() string { return "provider-thread" }

func (c *answeringConversation) Capabilities() ports.ChatCapabilities {
	caps, _ := c.chat.Probe(context.Background())
	return caps
}

func (c *answeringConversation) SendTurn(_ context.Context, msg ports.ChatUserMessage) (ports.ChatTurnRef, error) {
	c.chat.mu.Lock()
	defer c.chat.mu.Unlock()
	c.chat.sent = append(c.chat.sent, msg.Text)
	return ports.ChatTurnRef{ProviderTurnID: uuid.NewString()}, nil
}

func (c *answeringConversation) Events() <-chan ports.ChatEvent { return c.events }

func (c *answeringConversation) Close() error {
	c.once.Do(func() { close(c.events) })
	return nil
}

func (*answeringConversation) Interrupt(context.Context, string) error { return nil }

func (*answeringConversation) ResolveRequest(context.Context, string, ports.ChatDecision) error {
	return nil
}

// unconfirmedStopChat stops the controller but cannot say the agent is gone.
type unconfirmedStopChat struct{ chatLauncher }

func (c unconfirmedStopChat) StopChat(ctx context.Context, id domain.SessionID) error {
	return errors.Join(c.chatLauncher.StopChat(ctx, id), errors.New("host remains alive"))
}

type anyAgents struct{}

func (anyAgents) Agent(domain.AgentHarness) (ports.Agent, bool) { return anyAgent{}, true }

type anyAgent struct{ ports.Agent }

type keptWorkspace struct{ ports.Workspace }

func TestAnAnswerForARefusedWorkerWaitsForItsResume(t *testing.T) {
	ctx := context.Background()
	d := newAnsweredDecision(t, domain.ActivityIdle)
	d.owner.Metadata.Branch, d.owner.Metadata.WorkspacePath = "ao/shop-2/root", t.TempDir()
	d.owner.Metadata.ProviderConversationID = "provider-thread"
	if err := d.store.UpdateSession(ctx, d.owner); err != nil {
		t.Fatal(err)
	}
	agent := &answeringChat{}
	chat := chatsvc.New(chatsvc.Options{Store: d.store, Sessions: d.store, NewID: uuid.NewString, Drivers: agent})
	t.Cleanup(func() { chat.StopAll(context.Background()) })
	if _, err := chat.StartChat(ctx, chatsvc.StartConfig{
		SessionID: d.owner.ID, ProjectID: d.owner.ProjectID, Harness: d.owner.Harness, WorkspacePath: d.owner.Metadata.WorkspacePath,
	}); err != nil {
		t.Fatal(err)
	}
	// Nothing is recorded about a chat host, so the forced end refuses too.
	manager := sessionmanager.New(sessionmanager.Deps{
		Store: d.store, Chat: unconfirmedStopChat{chatLauncher{svc: chat}}, Lifecycle: lifecycle.New(d.store, nil),
		Agents: anyAgents{}, Workspace: keptWorkspace{}, DataDir: t.TempDir(),
		LookPath: func(string) (string, error) { return "/bin/true", nil }, Logger: slog.New(slog.DiscardHandler),
	})
	if _, err := manager.Kill(ctx, d.owner.ID); !errors.Is(err, sessionmanager.ErrWorkerStopUnconfirmed) {
		t.Fatalf("archive = %v, want it refused", err)
	}

	var handedOver []domain.SessionID
	run := d.deliverer(ownerThroughManager{Manager: manager, owner: d.owner.ID, sent: &handedOver})
	pending := func(when string) {
		t.Helper()
		stored, _, err := d.store.GetDecisionCall(ctx, d.call.ID)
		if err != nil || stored.Delivery != domain.DecisionDeliveryPending || len(handedOver) != 0 || len(agent.messages()) != 0 {
			t.Fatalf("%s: delivery=%q handed over=%v sent=%v err=%v, want it pending", when, stored.Delivery, handedOver, agent.messages(), err)
		}
	}
	run(t, 0, 1)
	pending("after the refusal")
	// Past the time a busy worker's answer goes to the orchestrator.
	run(t, time.Hour, 1)
	pending("an hour later")

	if _, err := manager.ResumeAgentWithMode(ctx, d.owner.ID); err != nil {
		t.Fatal(err)
	}
	run(t, time.Hour+time.Second, 0)
	run(t, time.Hour+2*time.Second, 0)

	stored, _, err := d.store.GetDecisionCall(ctx, d.call.ID)
	if err != nil || stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != d.owner.ID || len(handedOver) != 0 {
		t.Fatalf("delivery=%q to=%s handed over=%v err=%v, want sent to the worker", stored.Delivery, stored.DeliveredTo, handedOver, err)
	}
	if sent := agent.messages(); len(sent) != 1 || !strings.Contains(sent[0], "Blue") {
		t.Fatalf("the agent got %q, want the answer once", sent)
	}
}
