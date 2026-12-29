package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
	"github.com/aoagents/agent-orchestrator/backend/pkg/askuser"
)

// chatWithALastingAgent is a chat whose agent keeps running when the daemon stops.
func chatWithALastingAgent(t *testing.T) *harness {
	t.Helper()
	agent := newFakeConversation()
	h := newHarnessWithConversationAndStoreForHarness(t, &terminatingConversation{fakeConversation: agent},
		func(st *sqlite.Store) chatsvc.Store { return st }, domain.HarnessCodex)
	h.conv = agent
	return h
}

// leaveOpen asks questions no one answers and returns their request.
func (h *harness) leaveOpen(t *testing.T, questions ...askuser.Question) string {
	t.Helper()
	asked, err := h.ctrl.AskQuestions(context.Background(), questions, 0)
	if err != nil || asked.Status != askuser.StatusPending {
		t.Fatalf("ask = %+v, %v, want it left open", asked, err)
	}
	return asked.RequestID
}

// restartKeepingAgent is a new daemon attached to the agent that kept running.
func (h *harness) restartKeepingAgent(t *testing.T) (*harness, *fakeConversation) {
	t.Helper()
	h.svc.StopAll(context.Background())
	agent := keptAgent()
	return waitingChat{st: h.st}.reconnect(t, agent), agent.fakeConversation
}

// request returns a question's status and the action it was closed with, which
// the card words: accept, decline (Skipped) or cancel (Cancelled).
func (h *harness) request(t *testing.T, requestID string) (domain.ActivityStatus, string) {
	t.Helper()
	shown, err := h.st.LoadConversationSnapshot(context.Background(), h.ctrl.ConversationID())
	if err != nil {
		t.Fatal(err)
	}
	for _, activity := range shown.Activities {
		if activity.RequestID == requestID {
			var detail struct {
				Action string `json:"action"`
			}
			if err := json.Unmarshal(activity.Detail, &detail); err != nil {
				t.Fatal(err)
			}
			return activity.Status, detail.Action
		}
	}
	t.Fatalf("no request %s in %+v", requestID, shown.Activities)
	return "", ""
}

func TestAQuestionKeepsWorkingAfterARestart(t *testing.T) {
	first := askuser.Question{Question: "Which first?", Header: "Order", Options: []askuser.Option{{Label: "Tests"}, {Label: "Docs"}}}
	both := askuser.Question{Question: "Which systems?", MultiSelect: true, Options: []askuser.Option{{Label: "Mac"}, {Label: "Linux"}}}
	accept := func(content map[string]any) ports.ChatInputResponse {
		return ports.ChatInputResponse{Action: ports.ChatInputActionAccept, Content: content}
	}
	for name, tc := range map[string]struct {
		questions []askuser.Question
		response  ports.ChatInputResponse
		own       string // a message sent instead of a response
		sent      []string
	}{
		"a pick":         {questions: []askuser.Question{first}, response: accept(map[string]any{"question_0": "Docs"}), sent: []string{"Docs"}},
		"a written one":  {questions: []askuser.Question{first}, response: accept(map[string]any{"question_0_custom": "Neither"}), sent: []string{"Neither"}},
		"an open answer": {questions: []askuser.Question{{Question: "Why?"}}, response: accept(map[string]any{"question_0": "It is late"}), sent: []string{"It is late"}},
		"several": {
			questions: []askuser.Question{first, both, {Question: "Why?"}},
			response:  accept(map[string]any{"question_0": "Docs", "question_1": []any{"Mac", "Linux"}, "question_2": "It is late"}),
			sent:      []string{"Which first? Docs\nWhich systems? Mac; Linux\nWhy? It is late"},
		},
		"skipped":        {questions: []askuser.Question{first}, response: ports.ChatInputResponse{Action: ports.ChatInputActionDecline}},
		"closed":         {questions: []askuser.Question{first}, response: ports.ChatInputResponse{Action: ports.ChatInputActionCancel}},
		"an own message": {questions: []askuser.Question{first}, own: "never mind", sent: []string{"never mind"}},
	} {
		for restarts := 1; restarts <= 2; restarts++ {
			t.Run(fmt.Sprintf("%s, restarts=%d", name, restarts), func(t *testing.T) {
				ctx := context.Background()
				h := chatWithALastingAgent(t)
				request := h.leaveOpen(t, tc.questions...)
				var agent *fakeConversation
				for range restarts {
					h, agent = h.restartKeepingAgent(t)
				}
				if got, _ := h.request(t, request); got != domain.ActivityStatusPending || !h.svc.CanAnswer(testSession, request) {
					t.Fatalf("after the restart the question is %s, answerable %v", got, h.svc.CanAnswer(testSession, request))
				}

				var err error
				closedAs := tc.response.Action
				if tc.own != "" {
					// As without a restart.
					closedAs = ports.ChatInputActionCancel
					_, err = h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: tc.own, ClientMessageID: "own", Origin: domain.MessageOriginHuman})
				} else {
					err = h.svc.ResolveInput(ctx, testSession, request, tc.response)
				}
				if err != nil {
					t.Fatal(err)
				}
				if got, action := h.request(t, request); got != domain.ActivityStatusResolved || action != string(closedAs) || h.svc.CanAnswer(testSession, request) {
					t.Errorf("once answered the question is %s as %q, want %q, answerable %v", got, action, closedAs, h.svc.CanAnswer(testSession, request))
				}
				if got := agent.sentTexts(); !slices.Equal(got, tc.sent) {
					t.Errorf("sent to the agent = %q, want %q", got, tc.sent)
				}
			})
		}
	}
}

// A restart can leave a question open with no agent attached. A move must not close it unasked.
func TestAMoveRefusesAnOpenQuestionThatLostItsAgent(t *testing.T) {
	ctx := context.Background()
	h := chatWithALastingAgent(t)
	request := h.leaveOpen(t, askuser.Question{Question: "Why?"})
	h.svc.StopAll(ctx)
	if _, err := h.svc.Controller(testSession); !errors.Is(err, chatsvc.ErrNoController) {
		t.Fatalf("Controller = %v, want ErrNoController", err)
	}

	if busy, err := h.svc.ChatMidTurn(ctx, testSession); err != nil || !busy {
		t.Fatalf("mid-turn = %v, %v; want a question to count", busy, err)
	}
	var kept []domain.SessionTransferMessage
	keep := func(messages []domain.SessionTransferMessage) error { kept = messages; return nil }
	if err := h.svc.HoldChatForMove(ctx, testSession, false, keep); !errors.Is(err, chatsvc.ErrTurnRunning) || kept != nil {
		t.Fatalf("hold = %v, kept %+v; want ErrTurnRunning", err, kept)
	}
	if got, _ := h.request(t, request); got != domain.ActivityStatusPending {
		t.Fatalf("the refused move left the question %s", got)
	}

	if err := h.svc.HoldChatForMove(ctx, testSession, true, keep); err != nil || len(kept) != 1 {
		t.Fatalf("stopping hold = %v, kept %+v; want the note about the question", err, kept)
	}
	if got, _ := h.request(t, request); got == domain.ActivityStatusPending {
		t.Fatal("the move left the question open")
	}
}

// The turn that asked can still run at the restart. Its end must read as waiting
// for the user, and a later turn's end must not say so again.
func TestAChatReadsWaitingWhenTheTurnThatAskedEndsAfterARestart(t *testing.T) {
	ctx := context.Background()
	h := chatWithALastingAgent(t)
	sent, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go", ClientMessageID: "go", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: sent.ProviderTurnID})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Turns) == 1 && s.Turns[0].StartedAt != nil })
	h.leaveOpen(t, askuser.Question{Question: "Which first?"})

	h, agent := h.restartKeepingAgent(t)
	waits := func() int {
		return countActivitySignals(h.activity.snapshot(), domain.ActivityWaitingInput, "chat.input.requested")
	}
	agent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: sent.ProviderTurnID, TurnState: domain.TurnStateCompleted})
	h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return waits() == 1 })

	h, agent = h.restartKeepingAgent(t)
	agent.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "other"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "other", TurnState: domain.TurnStateCompleted},
	)
	h.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
		return hasActivitySignal(h.activity.snapshot(), domain.ActivityIdle, "chat.turn.completed")
	})
	if got := waits(); got != 0 {
		t.Errorf("a question the user was told of was announced again %d times", got)
	}
}

// A daemon before this one could lose a question and leave it open though the
// user wrote instead of answering. It must not come back to life.
func TestAQuestionTheUserWrotePastStaysClosedAfterARestart(t *testing.T) {
	ctx := context.Background()
	question := askuser.Question{Question: "Which first?"}
	for name, tc := range map[string]struct {
		msg  ports.ChatUserMessage
		want domain.ActivityStatus
	}{
		"the user wrote": {
			msg:  ports.ChatUserMessage{Text: "docs", ClientMessageID: "own", Origin: domain.MessageOriginHuman},
			want: domain.ActivityStatusResolved,
		},
		"another session wrote": {
			msg:  ports.ChatUserMessage{Text: "news", ClientMessageID: "note", Origin: domain.MessageOriginAutomation},
			want: domain.ActivityStatusPending,
		},
		"the user answered another question": {
			msg:  ports.ChatUserMessage{Text: "docs", ClientMessageID: ports.ChatInputAnswerPrefix + "ao-ask-other", Origin: domain.MessageOriginHuman},
			want: domain.ActivityStatusPending,
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := chatWithALastingAgent(t)
			// Written straight to the store, so this chat does not hold it either.
			message, schema := askuser.Form([]askuser.Question{question})
			detail, err := json.Marshal(map[string]any{"message": message, "schema": schema})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.st.UpsertActivity(ctx, h.ctrl.ConversationID(), "", domain.ConversationActivity{
				ID: "lost", ProviderItemID: "ao-ask-lost", RequestID: "ao-ask-lost", Kind: domain.ActivityKindUserInput,
				Status: domain.ActivityStatusPending, Summary: message, Detail: detail,
			}, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if _, err := h.svc.Send(ctx, testSession, tc.msg); err != nil {
				t.Fatal(err)
			}

			h, _ = h.restartKeepingAgent(t)
			if got, action := h.request(t, "ao-ask-lost"); got != tc.want || (action == "cancel") != (tc.want == domain.ActivityStatusResolved) {
				t.Errorf("the question is %s as %q, want %s", got, action, tc.want)
			}
			if got, want := h.svc.CanAnswer(testSession, "ao-ask-lost"), tc.want == domain.ActivityStatusPending; got != want {
				t.Errorf("answerable = %v, want %v", got, want)
			}
		})
	}
}

// A message still waiting in the queue closes the question when it is sent, as
// it does without a restart.
func TestAWaitingMessageDoesNotCloseAQuestionAtARestart(t *testing.T) {
	ctx := context.Background()
	h := chatWithALastingAgent(t)
	running, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "go", ClientMessageID: "go", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: running.ProviderTurnID})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Turns) == 1 && s.Turns[0].StartedAt != nil })
	request := h.leaveOpen(t, askuser.Question{Question: "Which first?"})
	if waiting, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "later", ClientMessageID: "later", Origin: domain.MessageOriginHuman}); err != nil || waiting.State != domain.TurnStateQueued {
		t.Fatalf("second message = %+v, %v, want it queued", waiting, err)
	}

	h, agent := h.restartKeepingAgent(t)
	if !h.svc.CanAnswer(testSession, request) {
		t.Fatal("a message still waiting closed the question")
	}
	agent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: running.ProviderTurnID, TurnState: domain.TurnStateCompleted})
	if got := awaitSentTexts(agent, 1); !slices.Equal(got, []string{"later"}) {
		t.Fatalf("sent to the agent = %q", got)
	}
	if got, _ := h.request(t, request); got != domain.ActivityStatusResolved {
		t.Errorf("once the message was sent the question is %s", got)
	}
}

// Sending a failed turn again asks again, if it still has to.
func TestAQuestionOfARetriedTurnStaysClosedAfterARestart(t *testing.T) {
	ctx := context.Background()
	for _, retried := range []bool{false, true} {
		t.Run(fmt.Sprintf("retried=%v", retried), func(t *testing.T) {
			h := chatWithALastingAgent(t)
			start := func(text string) domain.ConversationTurn {
				turn, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: text, ClientMessageID: text, Origin: domain.MessageOriginAutomation})
				if err != nil {
					t.Fatal(err)
				}
				h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: turn.ProviderTurnID})
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					return slices.ContainsFunc(s.Turns, func(got domain.ConversationTurn) bool { return got.ID == turn.ID && got.StartedAt != nil })
				})
				return turn
			}
			end := func(turn domain.ConversationTurn, state domain.TurnState) {
				h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: turn.ProviderTurnID, TurnState: state})
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					return slices.ContainsFunc(s.Turns, func(got domain.ConversationTurn) bool { return got.ID == turn.ID && got.State == state })
				})
				h.advance(time.Second)
			}
			end(start("earlier"), domain.TurnStateCompleted)
			turn := start("go")
			request := h.leaveOpen(t, askuser.Question{Question: "Which first?"})
			end(turn, domain.TurnStateFailed)
			if retried {
				if _, err := h.svc.RetryTurn(ctx, testSession, turn.ID); err != nil {
					t.Fatal(err)
				}
			}

			h, _ = h.restartKeepingAgent(t)
			if got := h.svc.CanAnswer(testSession, request); got == retried {
				t.Errorf("answerable = %v", got)
			}
			if got, action := h.request(t, request); (got == domain.ActivityStatusResolved) != retried || (action == "cancel") != retried {
				t.Errorf("the question is %s as %q", got, action)
			}
		})
	}
}

// A project's chat goes on under a new orchestrator. It must not be given an
// answer to a question the one before it asked.
func TestAQuestionOfAReplacedOrchestratorStaysClosedAfterARestart(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	daemon := func(name string, session domain.SessionID, conv ports.ChatConversation, thread string) *harness {
		t.Helper()
		var ids atomic.Int32
		svc := chatsvc.New(chatsvc.Options{
			Store: st, Reader: fullSnapshotReader(st), Sessions: st,
			Drivers: fakeRegistry{driver: fakeDriver{conv: conv}}, Log: slog.New(slog.DiscardHandler),
			NewID: func() string { return fmt.Sprintf("%s-%d", name, ids.Add(1)) },
		})
		t.Cleanup(func() { svc.StopAll(context.Background()) })
		ctrl, err := svc.Start(ctx, chatsvc.StartConfig{
			SessionID: session, ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex,
			WorkspacePath: t.TempDir(), ProviderConversationID: thread,
		})
		if err != nil {
			t.Fatal(err)
		}
		return &harness{st: st, ctrl: ctrl, svc: svc}
	}
	first := daemon("first", testSession, newFakeConversation(), "")
	old := first.leaveOpen(t, askuser.Question{Question: "Which first?"})
	if err := first.svc.Stop(ctx, testSession); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	replacement, err := st.CreateSession(ctx, domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionProvisioning, Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now},
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	second := daemon("second", replacement.ID, &terminatingConversation{fakeConversation: newFakeConversation()}, "")
	if got, _ := second.request(t, old); got != domain.ActivityStatusFailed {
		t.Fatalf("under the new orchestrator the old question is %s, want it expired", got)
	}
	own := second.leaveOpen(t, askuser.Question{Question: "And then?"})
	second.svc.StopAll(ctx)

	after := daemon("after", replacement.ID, keptAgent(), "thread-1")
	if got, action := after.request(t, old); got != domain.ActivityStatusFailed || action != "" || after.svc.CanAnswer(replacement.ID, old) {
		t.Errorf("the replaced orchestrator's question is %s as %q, answerable %v, want it expired", got, action, after.svc.CanAnswer(replacement.ID, old))
	}
	if got, _ := after.request(t, own); got != domain.ActivityStatusPending || !after.svc.CanAnswer(replacement.ID, own) {
		t.Errorf("the new orchestrator's own question is %s, answerable %v", got, after.svc.CanAnswer(replacement.ID, own))
	}
}

// attach is a new daemon that starts or rejoins the session's current agent.
func (h *harness) attach(t *testing.T, name string, conv ports.ChatConversation) *harness {
	t.Helper()
	ctx := context.Background()
	record, _, err := h.st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	var ids atomic.Int32
	svc := chatsvc.New(chatsvc.Options{
		Store: h.st, Reader: fullSnapshotReader(h.st), Sessions: h.st,
		Drivers: fakeRegistry{driver: fakeDriver{conv: conv}}, Log: slog.New(slog.DiscardHandler),
		NewID: func() string { return fmt.Sprintf("%s-%d", name, ids.Add(1)) },
	})
	t.Cleanup(func() { svc.StopAll(context.Background()) })
	ctrl, err := svc.Start(ctx, chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: record.Harness,
		WorkspacePath: t.TempDir(), ProviderConversationID: record.Metadata.ProviderConversationID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{st: h.st, ctrl: ctrl, svc: svc}
}

// movedToAnotherAccount is the chat once another account's agent has taken it over.
func (h *harness) movedToAnotherAccount(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	if err := h.svc.PrepareChatHandoff(ctx, testSession, domain.SessionInterfaceTransitionInterrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Stop(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	startAccountMove(t, h.st, testSession, domain.SessionInterfaceTransitionSourceStopped)
	return h.attach(t, "moved", &terminatingConversation{fakeConversation: newFakeConversation()})
}

// A switch to another agent or account goes on with a question open when it is
// forced. The agent that takes over must not be given an answer to it, neither
// at once nor after a restart.
func TestAQuestionOpenAtASwitchExpires(t *testing.T) {
	ctx := context.Background()
	question := askuser.Question{Question: "Which first?"}
	forced := func(t *testing.T, svc *chatsvc.Service, reset bool) {
		t.Helper()
		result, err := svc.SwitchProviderReport(ctx, testSession, domain.ProviderSwitchRequest{
			TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "forced", Force: true, ResetContext: reset,
		})
		if err != nil || !result.FailedApprovals {
			t.Fatalf("forced switch = %+v, %v, want it to report the closed question", result, err)
		}
	}
	// Each leaves a question open, switches, and returns the chat on the new agent.
	for name, switched := range map[string]func(t *testing.T) (*harness, string){
		"agent": func(t *testing.T) (*harness, string) {
			h, _, _ := newEditHarness(t, false)
			request := h.leaveOpen(t, question)
			forced(t, h.svc, false)
			return h, request
		},
		"agent, starting afresh": func(t *testing.T) (*harness, string) {
			h, _, _ := newEditHarness(t, false)
			request := h.leaveOpen(t, question)
			forced(t, h.svc, true)
			return h, request
		},
		"agent that had exited": func(t *testing.T) (*harness, string) {
			h, _, _ := newEditHarness(t, false)
			request := h.leaveOpen(t, question)
			svc, _ := coldSwitchAfterDaemonRestart(t, h)
			forced(t, svc, false)
			return &harness{st: h.st, ctrl: h.ctrl, svc: svc}, request
		},
		"agent that had exited, with a message waiting": func(t *testing.T) (*harness, string) {
			h, _, _ := newEditHarness(t, false)
			for _, text := range []string{"go", "waits"} {
				if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: text, ClientMessageID: text, Origin: domain.MessageOriginHuman}); err != nil {
					t.Fatal(err)
				}
			}
			request := h.leaveOpen(t, question)
			h.conv.emit(
				ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"},
				ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)},
			)
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				states := turnStateByText(t, s)
				return states["go"] == domain.TurnStateFailed && states["waits"] == domain.TurnStateQueued
			})
			svc, _ := coldSwitchAfterDaemonRestart(t, h)
			if keep, err := svc.HeldQueueMayStay(ctx, h.ctrl.ConversationID()); err != nil || !keep {
				t.Fatalf("the switch keeps the message = %v, %v, so this test shows nothing", keep, err)
			}
			forced(t, svc, false)
			return &harness{st: h.st, ctrl: h.ctrl, svc: svc}, request
		},
		"account": func(t *testing.T) (*harness, string) {
			h := newHarness(t)
			request := h.leaveOpen(t, question)
			return h.movedToAnotherAccount(t), request
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, old := switched(t)
			expired := func(when string, h *harness) {
				t.Helper()
				if got, action := h.request(t, old); got != domain.ActivityStatusFailed || action != "" || h.svc.CanAnswer(testSession, old) {
					t.Errorf("%s the old agent's question is %s as %q, answerable %v, want it expired", when, got, action, h.svc.CanAnswer(testSession, old))
				}
			}
			expired("after the switch", h)
			current, err := h.svc.Controller(testSession)
			if err != nil {
				t.Fatal(err)
			}
			own := (&harness{ctrl: current}).leaveOpen(t, question)
			h.svc.StopAll(ctx)

			agent := keptAgent()
			agent.providerConversationID = current.ProviderConversationID()
			after := h.attach(t, "after", agent)
			expired("after the restart", after)
			if got, _ := after.request(t, own); got != domain.ActivityStatusPending || !after.svc.CanAnswer(testSession, own) {
				t.Errorf("the new agent's own question is %s, answerable %v", got, after.svc.CanAnswer(testSession, own))
			}
			assertNothingSent(t, agent.fakeConversation)
		})
	}
}

// An approval left open at an account move expires like a question, whether or
// not the agent asked for it in a turn.
func TestAnApprovalOpenAtAnAccountMoveExpires(t *testing.T) {
	for name, turn := range map[string]string{"in a turn": "provider-turn-1", "outside a turn": ""} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if turn != "" {
				startRunningTurn(t, h, "go", turn)
			}
			h.conv.emit(ports.ChatEvent{
				Kind: ports.ChatEventApprovalRequested, ProviderTurnID: turn, ProviderItemID: "approval", RequestID: "approval",
				ActivityKind: domain.ActivityKindCommand, ActivityStatus: domain.ActivityStatusPending, Summary: "Run tests",
				Decisions: []ports.ChatDecisionOption{{ID: "accept", Label: "Approve", Kind: ports.ChatDecisionAllowOnce}},
			})
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				return slices.ContainsFunc(s.Activities, func(a domain.ConversationActivity) bool {
					return a.RequestID == "approval" && a.Status == domain.ActivityStatusPending
				})
			})

			moved := h.movedToAnotherAccount(t)
			if got, _ := moved.request(t, "approval"); got != domain.ActivityStatusFailed {
				t.Errorf("after the move the approval is %s, want it expired", got)
			}
			moved.svc.StopAll(context.Background())
			agent := keptAgent()
			after := moved.attach(t, "after", agent)
			if got, _ := after.request(t, "approval"); got != domain.ActivityStatusFailed {
				t.Errorf("after the restart the approval is %s, want it expired", got)
			}
			assertNothingSent(t, agent.fakeConversation)
		})
	}
}
