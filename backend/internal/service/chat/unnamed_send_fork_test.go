package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
	"github.com/aoagents/agent-orchestrator/backend/pkg/askuser"
)

func (s sendRoute) Send(ctx context.Context, id domain.SessionID, message string, attachment *ports.SpawnAttachment) error {
	return s.manager.Send(ctx, id, message, attachment)
}

const gitStep = "Commit all uncommitted changes with a clear message. Do not push."

// clickGitStep sends what the app's git step buttons send: a text and no sender.
func clickGitStep(t *testing.T, h *harness) {
	t.Helper()
	(&queuedReports{harness: h, t: t}).post("send", "", map[string]any{"message": gitStep})
}

// A person clicked the git step, so it takes along what they left waiting.
func TestAGitStepSendsThePersonsHeldMessages(t *testing.T) {
	for _, state := range []domain.TurnState{domain.TurnStateFailed, domain.TurnStateRecovered, domain.TurnStateInterrupted} {
		t.Run(string(state), func(t *testing.T) {
			q := newQueuedReports(t)
			q.send("fix the login")
			q.endRunningTurn(state)

			clickGitStep(t, q.harness)
			q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
			assertGitStepFollows(t, q.conv.sentTexts()[1], "fix the login")
		})
	}
}

func assertGitStepFollows(t *testing.T, sent string, typed ...string) {
	t.Helper()
	for _, once := range append(typed, gitStep) {
		if strings.Count(sent, once) != 1 {
			t.Fatalf("the agent is sent %q, want %q once", sent, once)
		}
	}
	if strings.Index(sent, typed[0]) > strings.Index(sent, gitStep) {
		t.Fatalf("the agent is sent %q, want what was typed first", sent)
	}
}

func TestAGitStepWakesAChatThatHoldsThePersonsMessages(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed, Err: errors.New("provider broke")})
	agent := keptAgent()
	svc, _, _, _ := waiting.replaceableDaemon(t, agent)
	ctx := context.Background()
	record, _, err := waiting.st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	asleep := time.Now().UTC()
	if applied, err := waiting.st.SetSessionHibernated(ctx, testSession, record.Revision, &asleep); err != nil || !applied {
		t.Fatalf("hibernate = %v, %v", applied, err)
	}

	clickGitStep(t, &harness{st: waiting.st, svc: svc})
	got := awaitSentTexts(agent.fakeConversation, 1)
	if len(got) != 1 {
		t.Fatalf("sent to the agent = %q, want one input", got)
	}
	assertGitStepFollows(t, got[0], "second", "third")
}

// A session that names no sender in the message is still a session.
func TestASessionsUnnamedSendWaitsWithThePersonsHeldMessages(t *testing.T) {
	q := newQueuedReports(t)
	q.send("fix the login")
	q.failRunningTurn()

	q.post("send", q.worker, map[string]any{"message": "main is green"})
	q.sentCount(1)
}

// In every other way a git step is not the person's own message.
func TestAGitStepLeavesTheAgentsQuestionOpen(t *testing.T) {
	h := chatWithALastingAgent(t)
	asked := h.leaveOpen(t, askuser.Question{Question: "Which first?"})

	clickGitStep(t, h)
	h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(h.conv.sentMessages()) == 1 })
	if status, action := h.request(t, asked); status != domain.ActivityStatusPending || action != "" {
		t.Fatalf("the question is %s as %q, want it open", status, action)
	}
	record, _, err := h.st.GetSession(context.Background(), testSession)
	if err != nil || strings.Contains(record.Metadata.LatestUserPrompt, gitStep) {
		t.Fatalf("latest prompt = %q, %v, want no git step", record.Metadata.LatestUserPrompt, err)
	}
}

func TestAGitStepWaitsOutAUsageLimit(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	turn, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "finish this task", ClientMessageID: "limited", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: turn.ProviderTurnID,
		TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
	failedTurnSnapshot(t, h, turn.ID)

	clickGitStep(t, h)
	assertTurnStaysQueued(t, h, gitStep)
	if held, err := h.st.ConversationQueueHeld(ctx, h.ctrl.ConversationID(), h.now()); err != nil || !held {
		t.Fatalf("queue held = %v, %v", held, err)
	}
}
