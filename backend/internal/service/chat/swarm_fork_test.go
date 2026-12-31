package chat_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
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

// Worker reports and notes waiting for the orchestrator ride on the next goal.
// The agent gets them; the swarm keeps only what was typed.
func TestAGoalSentWhileReportsWaitIsSavedAsTyped(t *testing.T) {
	// The person's own block in the middle of the goal stays as typed.
	const typed = "Explain this:\n\n<ao-worker-reports>\nsample\n</ao-worker-reports>\n\nthen fix the parser\n\n" +
		"Requested workers (you may change them):\n1. builder: write the code\n2. reviewer: read it"
	check := func(t *testing.T, svc *chatsvc.Service, st *sqlite.Store, orchestrator, worker domain.SessionID, from string) {
		t.Helper()
		ctx := context.Background()
		now := time.Now().UTC()
		if _, err := st.CreateReport(ctx, domain.ReportRecord{
			ID: "report-1", SessionID: worker, ProjectID: testProject, State: domain.ReportCheckpoint, Note: "tests pass",
			CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
		svc.SetReportCoordinator(reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: st}))
		if _, err := svc.Send(ctx, orchestrator, ports.ChatUserMessage{
			Text: typed, ClientMessageID: domain.GoalMessageIDPrefix + "1", Origin: domain.MessageOriginHuman,
			StartedFrom: from, AgentNote: "a note for the agent",
		}); err != nil {
			t.Fatal(err)
		}
		snapshot, err := svc.Snapshot(ctx, orchestrator)
		if err != nil || len(snapshot.Messages) != 1 {
			t.Fatalf("messages = %+v, %v", snapshot.Messages, err)
		}
		sent := snapshot.Messages[0].Text
		if !strings.HasPrefix(sent, typed+"\n\n<ao-worker-reports>\n") ||
			!strings.Contains(sent, "tests pass") || !strings.Contains(sent, "a note for the agent") {
			t.Fatalf("the agent is sent %q", sent)
		}
		got, err := st.ListSwarms(ctx, domain.SwarmFilter{})
		if err != nil || len(got) != 1 || got[0].Goal != typed {
			t.Fatalf("swarms = %+v, %v", got, err)
		}
	}
	t.Run("running chat", func(t *testing.T) {
		h := newHarness(t)
		record, _, err := h.st.GetSession(context.Background(), testSession)
		if err != nil {
			t.Fatal(err)
		}
		record.Kind = domain.KindOrchestrator
		if err := h.st.UpdateSession(context.Background(), record); err != nil {
			t.Fatal(err)
		}
		check(t, h.svc, h.st, testSession, otherSession(t, h.st, "Builder", domain.SessionModeChat), domain.SwarmFromCommand)
		if sent := h.conv.sentTexts(); len(sent) != 1 || !strings.Contains(sent[0], "tests pass") {
			t.Errorf("the provider got %q", sent)
		}
	})
	t.Run("chat still starting", func(t *testing.T) {
		st, worker := openProvisioningStore(t, domain.SessionProvisionReady)
		orchestrator, err := st.CreateSession(context.Background(), domain.SessionRecord{
			ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
			ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		check(t, provisioningService(t, st), st, orchestrator.ID, worker, domain.SwarmFromNewTask)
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
	h.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
		return hasActivitySignal(h.activity.snapshot(), domain.ActivityActive, "chat.turn.started")
	})
	if _, err := h.ctrl.AskQuestions(ctx, []askuser.Question{{Question: "Which first?"}}, 0); err != nil {
		t.Fatal(err)
	}
	shown := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(s.Activities) == 1 })
	if turn := shown.Activities[0].TurnID; turn != "" || len(shown.Turns) != 1 || shown.Turns[0].State != domain.TurnStateRunning {
		t.Errorf("the question is held by turn %q of %+v, want none while one runs", turn, shown.Turns)
	}
	var detail struct {
		AskedInTurnID string `json:"askedInTurnId"`
	}
	if err := json.Unmarshal(shown.Activities[0].Detail, &detail); err != nil || detail.AskedInTurnID != sent.ID {
		t.Fatalf("question placement = %q, want %q, err = %v", detail.AskedInTurnID, sent.ID, err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: sent.ProviderTurnID, TurnState: domain.TurnStateCompleted})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == domain.TurnStateCompleted })
	work, err := swarmsvc.New(swarmsvc.Deps{Store: h.st, CanAnswer: h.svc.CanAnswer}).TurnlessWork(ctx, []string{string(testSession)})
	if err != nil || len(work.Waiting) != 1 {
		t.Fatalf("waiting after turn ended = %d, want 1, err = %v", len(work.Waiting), err)
	}
}

// A task waits on an open question for as long as a chat can take its answer,
// and no longer.
func TestTaskStatusCountsOnlyQuestionsThatCanBeAnswered(t *testing.T) {
	h := newHarnessForHarness(t, domain.HarnessCodex)
	ctx := context.Background()
	counted := func(chat *chatsvc.Service) int {
		t.Helper()
		work, err := swarmsvc.New(swarmsvc.Deps{Store: h.st, CanAnswer: chat.CanAnswer}).TurnlessWork(ctx, []string{string(testSession)})
		if err != nil {
			t.Fatal(err)
		}
		return len(work.Waiting)
	}
	ask := func(ctrl *chatsvc.Controller) {
		t.Helper()
		if _, err := ctrl.AskQuestions(ctx, []askuser.Question{{Question: "Which first?"}}, 0); err != nil {
			t.Fatal(err)
		}
	}

	ask(h.ctrl)
	// Other work sent into the chat leaves the question open and answerable.
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "meanwhile", Origin: domain.MessageOriginAutomation}); err != nil {
		t.Fatal(err)
	}
	if got := counted(h.svc); got != 1 {
		t.Errorf("counted while its controller holds it = %d, want 1", got)
	}

	h.svc.StopAll(ctx)
	after := waitingChat{st: h.st}.reconnect(t, keptAgent())
	if got := counted(after.svc); got != 1 {
		t.Errorf("counted after a restart that kept the agent = %d, want 1", got)
	}
	ask(after.ctrl)
	if got := counted(after.svc); got != 2 {
		t.Errorf("counted once asked again = %d, want 2", got)
	}
	// The chat host replays a provider's own request, so that stays answerable.
	if !after.svc.CanAnswer(testSession, "provider-approval") {
		t.Error("a provider's request reads as lost")
	}
	after.svc.StopAll(ctx)
	if got := counted(after.svc); got != 0 {
		t.Errorf("counted with no chat to answer in = %d, want 0", got)
	}
}

// doneReader reads every goal and worker as done.
type doneReader struct{}

func (doneReader) Goal(_ context.Context, id domain.SessionID, turn string) (domain.TaskStatus, error) {
	return domain.TaskStatus{Status: "done", TurnID: turn, SessionIDs: []string{string(id)}, Turns: []string{turn}}, nil
}

func (r doneReader) Worker(ctx context.Context, id domain.SessionID) (domain.TaskStatus, error) {
	return r.Goal(ctx, id, "")
}

// A swarm whose agent asked something stays open over a restart, and ends once
// the question is answered, skipped or closed on its card.
func TestAQuestionOpenOverARestartHoldsASwarmUntilItIsAnswered(t *testing.T) {
	for name, response := range map[string]ports.ChatInputResponse{
		"answered": {Action: ports.ChatInputActionAccept, Content: map[string]any{"question_0": "Docs"}},
		"skipped":  {Action: ports.ChatInputActionDecline},
		"closed":   {Action: ports.ChatInputActionCancel},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := chatWithALastingAgent(t)
			now := time.Now().UTC()
			sweepTwice := func(chat *chatsvc.Service) domain.SwarmState {
				t.Helper()
				swarms := swarmsvc.New(swarmsvc.Deps{Store: h.st, Reader: doneReader{}, Now: func() time.Time { return now },
					Log: slog.New(slog.DiscardHandler), CanAnswer: chat.CanAnswer})
				for range 2 {
					if err := swarms.Sweep(ctx); err != nil {
						t.Fatal(err)
					}
					// Past what holds the end of a swarm that waits for no answer.
					now = now.Add(time.Hour)
				}
				got, err := h.st.ListSwarms(ctx, domain.SwarmFilter{})
				if err != nil || len(got) != 1 {
					t.Fatalf("swarms = %+v, %v", got, err)
				}
				return got[0].State
			}

			goal, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "ship it", ClientMessageID: domain.GoalMessageIDPrefix + "1", Origin: domain.MessageOriginHuman})
			if err != nil {
				t.Fatal(err)
			}
			h.conv.emit(
				ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: goal.ProviderTurnID},
				ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: goal.ProviderTurnID, TurnState: domain.TurnStateCompleted},
			)
			h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == domain.TurnStateCompleted })
			request := h.leaveOpen(t, askuser.Question{Question: "Which first?", Options: []askuser.Option{{Label: "Tests"}, {Label: "Docs"}}})
			if got := sweepTwice(h.svc); got != domain.SwarmOpen {
				t.Fatalf("before the restart the swarm is %s", got)
			}

			h, _ = h.restartKeepingAgent(t)
			if got := sweepTwice(h.svc); got != domain.SwarmOpen {
				t.Fatalf("after the restart the swarm is %s", got)
			}
			if err := h.svc.ResolveInput(ctx, testSession, request, response); err != nil {
				t.Fatal(err)
			}
			if got := sweepTwice(h.svc); got != domain.SwarmDone {
				t.Errorf("once %s the swarm is %s", name, got)
			}
		})
	}
}
