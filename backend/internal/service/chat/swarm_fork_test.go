package chat_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
	"github.com/aoagents/agent-orchestrator/backend/pkg/askuser"
)

func TestAGoalSentThroughChatKeepsWhereItWasAsked(t *testing.T) {
	check := func(t *testing.T, svc *chatsvc.Service, st *sqlite.Store, session domain.SessionID) {
		t.Helper()
		ctx := context.Background()
		// Sent twice, as the app's Retry does when a reply was lost: still one swarm.
		for range 2 {
			if _, err := svc.Send(ctx, session, ports.ChatUserMessage{
				Text: "ship it", ClientMessageID: domain.GoalMessageIDPrefix + "1", Origin: domain.MessageOriginHuman,
				StartedInSessionID: session, StartedFrom: domain.SwarmFromCommand,
			}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := st.ListSwarms(ctx, domain.SwarmFilter{})
		if err != nil || len(got) != 1 || got[0].StartedInSessionID != session || got[0].StartedFrom != domain.SwarmFromCommand {
			t.Fatalf("swarms = %+v, %v", got, err)
		}
	}
	t.Run("running chat", func(t *testing.T) {
		h := newHarness(t)
		check(t, h.svc, h.st, testSession)
	})
	t.Run("chat still starting", func(t *testing.T) {
		st, session := openProvisioningStore(t, domain.SessionProvisionProvisioning)
		check(t, provisioningService(t, st), st, session)
	})
}

// `ao task status` reads a question no turn holds as still waiting on the user
// once the turn that asked it has ended, so AO must file its own under none.
func TestAQuestionAskedInATurnIsHeldByNoTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sent, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: sent.ProviderTurnID})
	if _, err := h.ctrl.AskQuestions(ctx, []askuser.Question{{Question: "Which first?"}}, 0); err != nil {
		t.Fatal(err)
	}
	shown := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Activities) == 1 })
	if turn := shown.Activities[0].TurnID; turn != "" || len(shown.Turns) != 1 || shown.Turns[0].State != domain.TurnStateRunning {
		t.Errorf("the question is held by turn %q of %+v, want none while one runs", turn, shown.Turns)
	}
}
