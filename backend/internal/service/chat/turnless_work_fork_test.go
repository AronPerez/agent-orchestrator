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
	adopted  [][]string
	messages []ports.ChatOpenMessage
}

func (a *turnlessWorkAgent) AdoptTurnlessWork(work ports.ChatTurnlessWork) {
	ids := []string{}
	for _, item := range work.Running {
		ids = append(ids, item.ProviderItemID)
	}
	a.adopted = append(a.adopted, ids)
	a.messages = append(a.messages, work.Messages...)
}

// readActive leaves the session as a daemon that stopped during work does.
func (w waitingChat) readActive(t *testing.T) {
	t.Helper()
	w.setActivity(t, domain.ActivityActive)
}

func (w waitingChat) setActivity(t *testing.T, state domain.ActivityState) {
	t.Helper()
	rec, _, err := w.st.GetSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	rec.Activity = domain.Activity{State: state, LastActivityAt: time.Now().UTC()}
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
		// The turn ended the work it belonged to.
		"before the last turn": {
			Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning,
			CreatedAt: waiting.running.RequestedAt.Add(-time.Hour),
		},
	} {
		row.ID, row.ProviderItemID, row.Summary = id, id, id
		at := row.CreatedAt
		if at.IsZero() {
			at = time.Now()
		}
		if err := waiting.st.UpsertActivity(context.Background(), waiting.running.ConversationID, "", row, at); err != nil {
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

func TestLiveReconnectHandsBackOnlyAnAllowedToolThatCanStillRun(t *testing.T) {
	decisions := `"decisions":[{"id":"yes","kind":"allow_once"},{"id":"no","kind":"reject_once"}]`
	for name, tc := range map[string]struct {
		detail string
		tool   domain.ActivityStatus
		want   []string
	}{
		"allowed, not reported":          {detail: `{"toolItemId":"tool","decision":"yes",` + decisions + `}`, want: []string{"tool"}},
		"allowed, announced":             {detail: `{"toolItemId":"tool","decision":"yes",` + decisions + `}`, tool: domain.ActivityStatusPending, want: []string{"tool"}},
		"allowed, ended":                 {detail: `{"toolItemId":"tool","decision":"yes",` + decisions + `}`, tool: domain.ActivityStatusCompleted},
		"refused":                        {detail: `{"toolItemId":"tool","decision":"no",` + decisions + `}`, tool: domain.ActivityStatusPending},
		"withdrawn":                      {detail: `{"toolItemId":"tool","resolvedBy":"provider",` + decisions + `}`},
		"allowed before the id was kept": {detail: `{"decision":"yes",` + decisions + `}`},
	} {
		t.Run(name, func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateInterrupted})
			waiting.readActive(t)
			rows := []domain.ConversationActivity{{
				ID: "approval", RequestID: "approval", ProviderItemID: "approval", Summary: "Run checks",
				Kind: domain.ActivityKindApproval, Status: domain.ActivityStatusResolved, Detail: []byte(tc.detail),
			}}
			if tc.tool != "" {
				rows = append(rows, domain.ConversationActivity{
					ID: "tool", ProviderItemID: "tool", Summary: "Run checks", Kind: domain.ActivityKindCommand, Status: tc.tool,
				})
			}
			for _, row := range rows {
				if err := waiting.st.UpsertActivity(context.Background(), waiting.running.ConversationID, "", row, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			agent := &turnlessWorkAgent{liveReconnectedConversation: keptAgent()}
			waiting.reconnect(t, agent)
			if len(agent.adopted) != 1 || !slices.Equal(agent.adopted[0], append([]string{}, tc.want...)) {
				t.Fatalf("tools handed back = %q, want once %q", agent.adopted, tc.want)
			}
		})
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

func TestLiveReconnectHandsBackOpenTurnlessMessages(t *testing.T) {
	for name, tc := range map[string]struct {
		state      domain.ActivityState
		request    bool
		handedBack bool
	}{
		"working":                  {state: domain.ActivityActive, handedBack: true},
		"waiting with a request":   {state: domain.ActivityWaitingInput, request: true, handedBack: true},
		"waiting on a failed turn": {state: domain.ActivityWaitingInput},
		"idle":                     {state: domain.ActivityIdle},
	} {
		t.Run(name, func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
			waiting.setActivity(t, tc.state)
			ctx, conversation := context.Background(), waiting.running.ConversationID
			if tc.request {
				if err := waiting.st.UpsertActivity(ctx, conversation, "", domain.ConversationActivity{
					ID: "approval", RequestID: "approval", ProviderItemID: "approval", Summary: "Run checks",
					Kind: domain.ActivityKindApproval, Status: domain.ActivityStatusPending,
				}, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range []string{"finished", "open"} {
				if err := waiting.st.AppendAssistantDelta(ctx, conversation, id, "", "Text of "+id, id, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if err := waiting.st.SettleAssistantMessage(ctx, conversation, "finished", "", "", "", time.Now()); err != nil {
				t.Fatal(err)
			}
			agent := &turnlessWorkAgent{liveReconnectedConversation: keptAgent()}
			waiting.reconnect(t, agent)
			var want []ports.ChatOpenMessage
			if tc.handedBack {
				want = []ports.ChatOpenMessage{{ProviderItemID: "open", Text: "Text of open"}}
			}
			if !slices.Equal(agent.messages, want) {
				t.Fatalf("messages handed back = %v, want %v", agent.messages, want)
			}
		})
	}
}
