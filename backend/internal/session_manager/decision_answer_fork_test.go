package sessionmanager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// heldSwitchChat pauses an account switch between the stopped source and the
// started target, when the session reads as exited and has no controller.
type heldSwitchChat struct {
	*transitionChat
	store            *transitionStore
	started, release chan struct{}
	immediate        []ports.ChatUserMessage
}

func (c *heldSwitchChat) StopChat(ctx context.Context, id domain.SessionID) error {
	// The real controller reports "exited" when it stops.
	rec := c.store.sessions[id]
	rec.Activity.State = domain.ActivityExited
	c.store.sessions[id] = rec
	return c.transitionChat.StopChat(ctx, id)
}

func (c *heldSwitchChat) StartChat(ctx context.Context, cfg ChatStart) (ChatStarted, error) {
	close(c.started)
	<-c.release
	return c.transitionChat.StartChat(ctx, cfg)
}

func (c *heldSwitchChat) SendIfIdle(_ context.Context, _ domain.SessionID, msg ports.ChatUserMessage) (bool, error) {
	c.immediate = append(c.immediate, msg)
	return true, nil
}

func TestDeliverDecisionAnswerIsRetriedAcrossAnAccountSwitch(t *testing.T) {
	ctx := context.Background()
	manager, store, _, base, _, _ := newAccountTransitionManager(t, domain.SessionModeChat)
	chat := &heldSwitchChat{transitionChat: base, store: store, started: make(chan struct{}), release: make(chan struct{})}
	manager.chat = chat
	transition, err := manager.StartAccountTransition(ctx, "session-1", "acct-b", domain.SessionInterfaceTransitionInterrupt)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-chat.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the switch never started its target")
	}

	during := manager.DeliverDecisionAnswer(ctx, "session-1", "Approved", "dent-1", time.Now())
	store.mu.Lock()
	queued := len(store.messages[transition.ID])
	store.mu.Unlock()
	close(chat.release)
	settled := awaitTransition(t, store, transition.ID)

	if !errors.Is(during, ErrOperationInProgress) || errors.Is(during, ErrAgentExited) {
		t.Errorf("answer during the switch = %v, want the retryable ErrOperationInProgress", during)
	}
	// Queued, a Stop could cancel an approval the ledger already recorded as sent.
	if queued != 0 || len(chat.immediate) != 0 {
		t.Errorf("answer during the switch was queued %d times and sent %d times, want neither", queued, len(chat.immediate))
	}
	if settled.Phase != domain.SessionInterfaceTransitionCompleted {
		t.Fatalf("switch settled as %s %s: %s", settled.Phase, settled.ErrorCode, settled.ErrorDetail)
	}
	if err := manager.DeliverDecisionAnswer(ctx, "session-1", "Approved", "dent-1", time.Now()); err != nil {
		t.Fatalf("answer after the switch = %v", err)
	}
	if len(chat.immediate) != 1 || chat.immediate[0].ClientMessageID != "decision:dent-1" {
		t.Fatalf("messages after the switch = %+v, want the answer once", chat.immediate)
	}
}

func TestDeliverDecisionAnswerToAnExitedSessionDependsOnTheOperationInProgress(t *testing.T) {
	for operation, want := range map[agentOperationKind]error{
		"":                              ErrAgentExited,
		agentOperationResume:            ErrResumeInProgress,
		agentOperationProviderSwitch:    ErrOperationInProgress,
		agentOperationInterfaceRecovery: ErrOperationInProgress,
		agentOperationReconcile:         ErrOperationInProgress,
		agentOperationRestore:           ErrOperationInProgress,
		agentOperationHibernate:         ErrOperationInProgress,
		agentOperationKill:              ErrOperationInProgress,
	} {
		t.Run("operation="+string(operation), func(t *testing.T) {
			launcher := &recordingLauncher{}
			manager, store, _ := newChatManager(t, launcher)
			rec := domain.SessionRecord{
				ID: "mer-chat", ProjectID: chatTestProject, Mode: domain.SessionModeChat,
				Activity: domain.Activity{State: domain.ActivityExited},
			}
			store.sessions[rec.ID] = rec
			if operation != "" {
				if err := manager.beginAgentOperation(context.Background(), rec.ID, operation); err != nil {
					t.Fatal(err)
				}
			}
			err := manager.DeliverDecisionAnswer(context.Background(), rec.ID, "Approved", "dent-1", time.Now())
			if !errors.Is(err, want) || errors.Is(err, ErrAgentExited) != errors.Is(want, ErrAgentExited) {
				t.Fatalf("DeliverDecisionAnswer() = %v, want %v", err, want)
			}
			if len(launcher.idleMessages) != 0 || len(launcher.relayed) != 0 {
				t.Fatalf("an exited session was sent the answer: %+v %v", launcher.idleMessages, launcher.relayed)
			}
		})
	}
}

// The prompt and the guide state the limit in words, next to the hand-over
// message they describe. If the limit changes, those words must change with it.
func TestAgentsAreToldBothReasonsAnAnswerGoesToTheOrchestrator(t *testing.T) {
	guide, err := os.ReadFile("../skillassets/using-ao/commands/decision.md")
	if err != nil {
		t.Fatal(err)
	}
	minutes := fmt.Sprintf("%.0f minutes", BackgroundStartLimit.Minutes())
	for name, tt := range map[string]struct{ text, want string }{
		"prompt": {
			buildSystemPromptText(systemPromptConfig{Role: sessionPromptRoleOrchestrator}),
			"- If the session that raised a call has ended, or has been busy for " + minutes + ", its answer goes to the project's orchestrator and begins \"Decision on a call raised by\". Carry it out or hand it to a worker, then record the outcome. If the message says the session has been busy, it may still be running: check it before you start a replacement.\n",
		},
		"guide": {
			strings.Join(strings.Fields(string(guide)), " "),
			"- `\"Decision on a call raised by\"` sends the project orchestrator the answer for a session that has ended or has been busy for " + minutes + ". A busy session may still be running: check it before you start a replacement.",
		},
	} {
		if !strings.Contains(tt.text, tt.want) {
			t.Errorf("%s is missing %q", name, tt.want)
		}
	}
}
