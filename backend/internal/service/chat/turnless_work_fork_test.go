package chat_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type turnlessWorkAgent struct {
	*liveReconnectedConversation
	adopted [][]string
}

func (a *turnlessWorkAgent) AdoptTurnlessWork(running []string) {
	a.adopted = append(a.adopted, running)
}

// readActive leaves the session as a daemon that stopped during work does.
func (w waitingChat) readActive(t *testing.T) {
	t.Helper()
	rec, _, err := w.st.GetSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	rec.Activity = domain.Activity{State: domain.ActivityActive, LastActivityAt: time.Now().UTC()}
	if err := w.st.UpdateSession(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func TestLiveReconnectHandsBackTurnlessWorkWithItsRunningTools(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateInterrupted})
	waiting.readActive(t)
	for id, row := range map[string]domain.ConversationActivity{
		"command":  {Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning},
		"tool":     {Kind: domain.ActivityKindMCPTool, Status: domain.ActivityStatusRunning},
		"finished": {Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusCompleted},
		"thought":  {Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusRunning},
		"child": {
			Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning,
			Detail: []byte(`{"parentProviderItemId":"launch"}`),
		},
	} {
		row.ID, row.ProviderItemID, row.Summary = id, id, id
		if err := waiting.st.UpsertActivity(context.Background(), waiting.running.ConversationID, "", row, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	agent := &turnlessWorkAgent{liveReconnectedConversation: keptAgent()}
	waiting.reconnect(t, agent)
	if len(agent.adopted) != 1 {
		t.Fatalf("work handed back %d times, want once", len(agent.adopted))
	}
	slices.Sort(agent.adopted[0])
	if want := []string{"command", "tool"}; !slices.Equal(agent.adopted[0], want) {
		t.Fatalf("running tools = %q, want %q", agent.adopted[0], want)
	}
}

func TestLiveReconnectDoesNotTakeARunningTurnForTurnlessWork(t *testing.T) {
	waiting := leaveMessagesWaiting(t, nil)
	waiting.readActive(t)
	agent := &turnlessWorkAgent{liveReconnectedConversation: keptAgent()}
	waiting.reconnect(t, agent)
	if len(agent.adopted) != 0 {
		t.Fatalf("work handed back = %q during a running turn, want none", agent.adopted)
	}
}
