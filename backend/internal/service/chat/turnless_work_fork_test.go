package chat_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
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
			// A subagent's launch is stored as reasoning too.
			add(domain.ConversationActivity{
				ProviderItemID: "launch", Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusRunning,
				Detail: []byte(`{"toolKind":"think"}`),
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

// leaveTextOpen stores text whose end the agent never reported, beside finished text
// and work that is not text.
func (w waitingChat) leaveTextOpen(t *testing.T) {
	t.Helper()
	ctx, conversation, at := context.Background(), w.running.ConversationID, time.Now()
	for _, id := range []string{"finished", "open"} {
		if err := w.st.AppendAssistantDelta(ctx, conversation, id, "", "Text of "+id, id, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.st.SettleAssistantMessage(ctx, conversation, "finished", "", "", "", at); err != nil {
		t.Fatal(err)
	}
	for id, row := range map[string]domain.ConversationActivity{
		"thought":          {Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusRunning},
		"finished thought": {Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusCompleted},
		"launch":           {Kind: domain.ActivityKindReasoning, Status: domain.ActivityStatusRunning, Detail: []byte(`{"toolKind":"think"}`)},
		"command":          {Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning},
	} {
		row.ID, row.ProviderItemID, row.Summary = id, id, "Summary of "+id
		if err := w.st.UpsertActivity(ctx, conversation, "", row, at); err != nil {
			t.Fatal(err)
		}
		if row.Kind == domain.ActivityKindReasoning {
			if _, err := w.st.AppendActivityStreamedText(ctx, conversation, id, "Text of "+id, at); err != nil {
				t.Fatal(err)
			}
		}
	}
}

type storedText struct {
	text string
	open bool
	end  domain.ActivityStatus
}

// turnlessText reads the messages and the reasoning of the chat that have no turn.
func (w waitingChat) turnlessText(t *testing.T) map[string]storedText {
	t.Helper()
	rows, err := w.st.LoadConversationSnapshot(context.Background(), w.running.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]storedText{}
	for _, message := range rows.Messages {
		if message.TurnID == "" {
			got[message.ProviderItemID] = storedText{text: message.Text, open: message.Streaming}
		}
	}
	for _, activity := range rows.Activities {
		if activity.TurnID == "" && activity.Kind == domain.ActivityKindReasoning {
			got[activity.ProviderItemID] = storedText{
				text: activity.StreamedText, open: activity.Status == domain.ActivityStatusRunning, end: activity.Status,
			}
		}
	}
	return got
}

func expectStoredText(t *testing.T, got, want map[string]storedText) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("stored text = %+v\nwant %+v", got, want)
	}
}

func finishedText() map[string]storedText {
	return map[string]storedText{
		"finished":         {text: "Text of finished"},
		"open":             {text: "Text of open"},
		"thought":          {text: "Text of thought", end: domain.ActivityStatusFailed},
		"finished thought": {text: "Text of finished thought", end: domain.ActivityStatusCompleted},
		"launch":           {text: "Text of launch", open: true, end: domain.ActivityStatusRunning},
	}
}

func replayed(message, thought string) []ports.ChatEvent {
	return []ports.ChatEvent{{
		Kind: ports.ChatEventMessageCompleted, ProviderEventID: "replayed message", ProviderItemID: "open", Text: message,
	}, {
		Kind: ports.ChatEventActivityCompleted, ProviderEventID: "replayed thought", ProviderItemID: "thought", Text: thought,
		ActivityKind: domain.ActivityKindReasoning, ActivityStatus: domain.ActivityStatusRecovered, Summary: "Reasoning",
	}}
}

// The process that wrote the text is gone, so nothing will report its end.
func TestNewAgentProcessFinishesTheTextOfTheLastOne(t *testing.T) {
	for name, tc := range map[string]struct {
		history []ports.ChatEvent
		end     domain.ActivityStatus
	}{
		"no history":               {end: domain.ActivityStatusFailed},
		"history with the text":    {history: replayed("Text of open", "Text of thought"), end: domain.ActivityStatusRecovered},
		"history with less of it":  {history: replayed("Text", "Text"), end: domain.ActivityStatusRecovered},
		"history without its text": {history: replayed("", ""), end: domain.ActivityStatusRecovered},
	} {
		for _, state := range []domain.ActivityState{domain.ActivityActive, domain.ActivityIdle, domain.ActivityWaitingInput} {
			t.Run(name+"/"+string(state), func(t *testing.T) {
				waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
				waiting.leaveTextOpen(t)
				waiting.setActivity(t, state)
				want := finishedText()
				want["thought"] = storedText{text: "Text of thought", end: tc.end}
				for range 2 { // a second restart changes nothing
					h := waiting.reconnect(t, &nativeHistoryConversation{fakeConversation: newFakeConversation(), events: tc.history})
					expectStoredText(t, waiting.turnlessText(t), want)
					h.svc.StopAll(context.Background())
				}
			})
		}
	}
}

func TestNewAgentProcessGoesOnWithFinishedText(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
	waiting.leaveTextOpen(t)
	conv := newFakeConversation()
	waiting.reconnect(t, conv)
	for _, event := range []ports.ChatEvent{
		{Kind: ports.ChatEventMessageDelta, ProviderItemID: "open", Delta: " and more"},
		{Kind: ports.ChatEventReasoningDelta, ProviderItemID: "thought", Delta: " and more"},
		// The new process knows only what it wrote itself.
		{Kind: ports.ChatEventMessageCompleted, ProviderItemID: "open", Text: " and more"},
		{
			Kind: ports.ChatEventActivityCompleted, ProviderItemID: "thought", Text: " and more", Summary: "Reasoning",
			ActivityKind: domain.ActivityKindReasoning, ActivityStatus: domain.ActivityStatusCompleted,
		},
	} {
		conv.emit(event)
	}
	want := finishedText()
	want["open"] = storedText{text: "Text of open and more"}
	want["thought"] = storedText{text: "Text of thought and more", end: domain.ActivityStatusCompleted}
	deadline := time.Now().Add(5 * time.Second)
	for !maps.Equal(waiting.turnlessText(t), want) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	expectStoredText(t, waiting.turnlessText(t), want)
}

func TestAnotherAgentFinishesTheTextOfTheLastOne(t *testing.T) {
	h, _, _ := newEditHarness(t, false)
	completeTurn(t, h, "start", "provider-turn-1")
	awaitIdleWithMessages(t, h, 2)
	conversation, err := h.st.ConversationForSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	chat := waitingChat{st: h.st, running: domain.ConversationTurn{ConversationID: conversation.ID}}
	chat.leaveTextOpen(t)
	if err := h.svc.SwitchProvider(context.Background(), testSession, domain.ProviderSwitchRequest{
		TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "switch",
	}); err != nil {
		t.Fatal(err)
	}
	expectStoredText(t, chat.turnlessText(t), finishedText())
}

func TestLiveReconnectLeavesOpenTextToItsAgent(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
	waiting.leaveTextOpen(t)
	waiting.setActivity(t, domain.ActivityIdle)
	waiting.reconnect(t, &turnlessWorkAgent{liveReconnectedConversation: keptAgent()})
	want := finishedText()
	want["open"] = storedText{text: "Text of open", open: true}
	want["thought"] = storedText{text: "Text of thought", open: true, end: domain.ActivityStatusRunning}
	expectStoredText(t, waiting.turnlessText(t), want)
}

// storeThatCannotFinishText fails the one write that finishes a lost agent's text.
type storeThatCannotFinishText struct {
	*store.Store
	calls int
}

func (s *storeThatCannotFinishText) FinishLostTurnlessText(context.Context, string, time.Time) error {
	s.calls++
	return errors.New("no")
}

func TestChatStartsWhenItsOpenTextCannotBeFinished(t *testing.T) {
	waiting := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateFailed})
	waiting.leaveTextOpen(t)
	st := &storeThatCannotFinishText{Store: waiting.st}
	svc := chatsvc.New(chatsvc.Options{
		Store: st, Reader: fullSnapshotReader(waiting.st), Sessions: waiting.st,
		Drivers: fakeRegistry{driver: fakeDriver{conv: newFakeConversation()}},
		Log:     slog.New(slog.DiscardHandler), NewID: uuid.NewString,
	})
	t.Cleanup(func() { svc.StopAll(context.Background()) })
	if _, err := svc.Start(context.Background(), chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex,
		WorkspacePath: t.TempDir(), ProviderConversationID: "thread-1",
	}); err != nil || st.calls != 1 {
		t.Fatalf("Start = %v after %d failed writes, want it to start after one", err, st.calls)
	}
}
