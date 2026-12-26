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
	work     ports.ChatTurnlessWork
}

func (a *turnlessWorkAgent) AdoptTurnlessWork(work ports.ChatTurnlessWork) {
	ids := []string{}
	for _, item := range work.Running {
		ids = append(ids, item.ProviderItemID)
	}
	a.adopted = append(a.adopted, ids)
	a.messages = append(a.messages, work.Messages...)
	a.work = work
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

func TestLiveReconnectHandsBackOpenTurnlessText(t *testing.T) {
	for name, tc := range map[string]struct {
		state     domain.ActivityState
		request   bool
		age       time.Duration
		nothing   bool
		keepState bool
		over      bool
		running   bool
	}{
		"working": {state: domain.ActivityActive, running: true},
		"working, text from before the last turn":    {state: domain.ActivityActive, age: time.Hour, running: true},
		"waiting with a request":                     {state: domain.ActivityWaitingInput, request: true, running: true},
		"waiting on a failed turn, text from after":  {state: domain.ActivityWaitingInput, keepState: true, running: true},
		"waiting on a failed turn, text from before": {state: domain.ActivityWaitingInput, age: time.Hour, keepState: true, over: true},
		"idle":    {state: domain.ActivityIdle, keepState: true, over: true},
		"stopped": {state: domain.ActivityExited, nothing: true},
	} {
		t.Run(name, func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
			waiting.setActivity(t, tc.state)
			ctx, conversation := context.Background(), waiting.running.ConversationID
			add := func(row domain.ConversationActivity, at time.Time) {
				t.Helper()
				row.ID, row.Summary = row.ProviderItemID, row.ProviderItemID
				if err := waiting.st.UpsertActivity(ctx, conversation, "", row, at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.request {
				add(domain.ConversationActivity{
					RequestID: "approval", ProviderItemID: "approval",
					Kind: domain.ActivityKindApproval, Status: domain.ActivityStatusPending,
				}, time.Now())
			}
			at := time.Now().Add(-tc.age)
			for _, id := range []string{"finished", "open"} {
				if err := waiting.st.AppendAssistantDelta(ctx, conversation, id, "", "Text of "+id, id, at); err != nil {
					t.Fatal(err)
				}
			}
			if err := waiting.st.SettleAssistantMessage(ctx, conversation, "finished", "", "", "", at); err != nil {
				t.Fatal(err)
			}
			add(domain.ConversationActivity{ProviderItemID: "thought", Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusRunning}, at)
			add(domain.ConversationActivity{ProviderItemID: "finished thought", Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusCompleted}, at)
			add(domain.ConversationActivity{
				ProviderItemID: "child's thought", Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusRunning,
				Detail: []byte(`{"parentProviderItemId":"launch"}`),
			}, at)
			add(domain.ConversationActivity{ProviderItemID: "command", Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning}, time.Now())
			agent := &turnlessWorkAgent{liveReconnectedConversation: keptAgent()}
			waiting.reconnect(t, agent)
			if tc.nothing {
				if len(agent.adopted) != 0 {
					t.Fatalf("work handed back = %+v, want none", agent.work)
				}
				return
			}
			if want := []ports.ChatOpenMessage{{ProviderItemID: "open", Text: "Text of open"}}; !slices.Equal(agent.messages, want) {
				t.Fatalf("messages handed back = %v, want %v", agent.messages, want)
			}
			if want := []string{"thought"}; !slices.Equal(agent.work.Reasoning, want) {
				t.Fatalf("reasoning handed back = %q, want %q", agent.work.Reasoning, want)
			}
			if agent.work.KeepState != tc.keepState || agent.work.Over != tc.over || (len(agent.work.Running) > 0) != tc.running {
				t.Fatalf("work handed back = %+v, want keep state %v, over %v, running tools %v", agent.work, tc.keepState, tc.over, tc.running)
			}
		})
	}
}

// Without open text there is nothing to finish in a chat that does not work.
func TestLiveReconnectLeavesAQuietChatWithoutOpenTextAlone(t *testing.T) {
	for _, state := range []domain.ActivityState{domain.ActivityIdle, domain.ActivityWaitingInput} {
		t.Run(string(state), func(t *testing.T) {
			waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
			waiting.setActivity(t, state)
			if err := waiting.st.UpsertActivity(context.Background(), waiting.running.ConversationID, "", domain.ConversationActivity{
				ID: "command", ProviderItemID: "command", Summary: "command",
				Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning,
			}, time.Now()); err != nil {
				t.Fatal(err)
			}
			agent := &turnlessWorkAgent{liveReconnectedConversation: keptAgent()}
			waiting.reconnect(t, agent)
			if len(agent.adopted) != 0 {
				t.Fatalf("work handed back = %+v, want none", agent.work)
			}
		})
	}
}
