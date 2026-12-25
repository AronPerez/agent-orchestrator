package chat_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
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
