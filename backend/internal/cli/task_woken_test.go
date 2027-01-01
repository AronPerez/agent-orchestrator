package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// serveTaskChats runs the real routes a task status reads, over store, for the CLI.
func serveTaskChats(t *testing.T, cfg testConfig, store *sqlite.Store, attaching func(domain.SessionRecord) bool, manager ...*startsWorkers) http.Handler {
	t.Helper()
	return serveTaskChatService(t, cfg, store, newTaskChatService(store, nil), attaching, manager...)
}

func newTaskChatService(store *sqlite.Store, drivers ports.ChatDriverRegistry) *chatsvc.Service {
	return chatsvc.New(chatsvc.Options{Store: store, Sessions: store, Drivers: drivers, NewID: uuid.NewString, PageReader: chatsvc.SnapshotPageReaderFunc(
		func(ctx context.Context, conversationID string, before, after, limit int64) (chatsvc.ConversationRows, error) {
			rows, err := store.LoadConversationSnapshotRange(ctx, conversationID, before, after, limit)
			return chatsvc.ConversationRows{
				Conversation: rows.Conversation, ActiveBranch: rows.ActiveBranch, Turns: rows.Turns, Messages: rows.Messages,
				Activities: rows.Activities, BatchedDeliveries: rows.BatchedDeliveries,
				OldestSequence: rows.OldestSequence, HasMoreBefore: rows.HasMoreBefore,
			}, err
		})})
}

func serveTaskChatService(t *testing.T, cfg testConfig, store *sqlite.Store, chats *chatsvc.Service, attaching func(domain.SessionRecord) bool, manager ...*startsWorkers) http.Handler {
	t.Helper()
	sessions := sessionsvc.Deps{Store: store}
	jobs := map[domain.SessionID][]ports.ChatBackgroundTask{}
	if len(manager) > 0 {
		sessions.Manager = manager[0]
		jobs = manager[0].jobs
	}
	router := httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{
		Conversations: reportsJobs{jobs: jobs, Service: chats},
		Projects:      projectsvc.New(store),
		Sessions:      sessionsvc.NewWithDeps(sessions),
		Backlog:       backlogsvc.New(backlogsvc.Deps{Store: store}),
		Reports:       reportsvc.New(reportsvc.Deps{Store: store}),
		Swarms:        swarmsvc.New(swarmsvc.Deps{Store: store, Attaching: attaching}),
		TaskStatus:    daemonTaskStatus,
	}, httpd.ControlDeps{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	writeRunFileFor(t, cfg, server)
	clearCallerEnv(t)
	return router
}

// newTaskChat is a chat session, still starting, with its own conversation.
func newTaskChat(t *testing.T, store *sqlite.Store, kind domain.SessionKind, at time.Time) (domain.SessionRecord, domain.ConversationRecord) {
	t.Helper()
	rec, err := store.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: "repo", Kind: kind, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.ConversationScopeSession
	if kind == domain.KindOrchestrator {
		scope = domain.ConversationScopeProject
	}
	conv, err := store.CreateConversation(context.Background(), "conv-"+string(rec.ID), scope, "repo", rec.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	return rec, conv
}

// queueTaskMessage leaves msg waiting for its turn, turnID, sent as a retry when
// retryOf is set, and the session ready.
func queueTaskMessage(t *testing.T, store *sqlite.Store, rec domain.SessionRecord, conv domain.ConversationRecord, msg domain.ConversationMessage, turnID, retryOf string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	// The store takes a message with no controller only for a starting session.
	_, err := store.SetSessionProvisionState(ctx, rec.ID, domain.SessionProvisionProvisioning, "", at)
	if err == nil && retryOf != "" {
		_, err = store.AppendRetryUserMessage(ctx, conv.ID, rec.ID, "", msg, turnID, retryOf, at)
	} else if err == nil {
		_, err = store.AppendUserMessage(ctx, conv.ID, rec.ID, "", msg, turnID, at)
	}
	if err == nil {
		_, err = store.SetSessionProvisionState(ctx, rec.ID, domain.SessionProvisionReady, "", at)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A chat agent woken by its own background job works with no turn, so the turns
// alone read a goal done while the agent is at work again.
func TestTaskStatusIsNotDoneWhileAWokenAgentWorks(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: start}))

	// tick orders turns and requests, as which came first decides whose a request is.
	clock := start
	tick := func() time.Time {
		clock = clock.Add(time.Millisecond)
		return clock
	}

	chat := func(kind domain.SessionKind) (domain.SessionRecord, domain.ConversationRecord) {
		t.Helper()
		return newTaskChat(t, store, kind, start)
	}
	// turn is a message to a session whose turn has started, or its retry.
	turn := func(rec domain.SessionRecord, conv domain.ConversationRecord, id string, retryOf ...string) {
		t.Helper()
		msg := domain.ConversationMessage{ID: "message-" + id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: id}
		queueTaskMessage(t, store, rec, conv, msg, id, strings.Join(retryOf, ""), start)
		must(store.MarkTurnDispatching(ctx, id))
		must(store.BindTurnToProvider(ctx, id, "provider-"+id, tick()))
	}
	completed := func(id string) {
		t.Helper()
		must(store.SettleTurnByID(ctx, id, domain.TurnStateCompleted, "", start.Add(time.Minute)))
	}

	boss, bossConv := chat(domain.KindOrchestrator)
	builder, builderConv := chat(domain.KindWorker)
	turn(boss, bossConv, "goal")
	must(store.UpsertActivity(ctx, bossConv.ID, "provider-goal", domain.ConversationActivity{
		ID: "spawn", ProviderItemID: "spawn", Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
		Summary: "spawn", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(builder.ID) + `"}`),
	}, start))
	turn(builder, builderConv, "work")
	completed("goal")
	completed("work")

	attaching := map[domain.SessionID]bool{}
	router := serveTaskChats(t, cfg, store, func(rec domain.SessionRecord) bool { return attaching[rec.ID] })

	// act puts a session in an activity it has been in for since.
	act := func(rec domain.SessionRecord, state domain.ActivityState, since time.Duration) {
		t.Helper()
		got, _, err := store.GetSession(ctx, rec.ID)
		must(err)
		got.Activity = domain.Activity{State: state, LastActivityAt: time.Now().UTC().Add(-since)}
		must(store.UpdateSession(ctx, got))
	}
	want := func(step, status string) {
		t.Helper()
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":goal", "--json")
		got := taskJSON(t, out)
		if got.Status != status || status == taskStatusRunning && got.Reason != "the agent is working on it" {
			t.Errorf("%s: status = %s (%s), want %s", step, got.Status, got.Reason, status)
		}
	}
	// ask leaves a request pending in a chat, filed under a provider turn or none.
	ask := func(conv domain.ConversationRecord, providerTurn string, kind domain.ActivityKind, request string) {
		t.Helper()
		must(store.UpsertActivity(ctx, conv.ID, providerTurn, domain.ConversationActivity{
			ID: request, ProviderItemID: request, RequestID: request, Kind: kind,
			Status: domain.ActivityStatusPending, Summary: "may I", Detail: []byte(`{}`),
		}, tick()))
	}
	answer := func(conv domain.ConversationRecord, request string) {
		t.Helper()
		must(store.ResolveApproval(ctx, conv.ID, request, `{}`, start))
	}
	wantAsk := func(step string, rec domain.SessionRecord) {
		t.Helper()
		out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":goal", "--json")
		got := taskJSON(t, out)
		if got.Status != taskStatusNeedsInput || got.Reason != "the agent is waiting for your answer or approval" ||
			ExitCode(err) != taskExitNeedsInput ||
			!strings.Contains(got.Fix, "session "+string(rec.ID)+" ") {
			t.Errorf("%s: status = %s (%s; %s), want needs_input naming %s", step, got.Status, got.Reason, got.Fix, rec.ID)
		}
	}
	// The swarm record reads with no turnless reader and holds the end itself.
	recordReadsDone := func(step string) {
		t.Helper()
		bare := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+string(boss.ID)+"/task", nil)
		if got, err := daemonTaskStatus(bare, router, string(boss.ID), "goal", nil, nil, nil); err != nil || got.Status != taskStatusDone {
			t.Errorf("the record's read while %s = %+v, %v; want done", step, got, err)
		}
	}
	want("everyone finished", taskStatusDone)

	act(builder, domain.ActivityWaitingInput, time.Second)
	ask(builderConv, "", domain.ActivityKindApproval, "approval-1")
	wantAsk("a woken worker asks for approval", builder)
	recordReadsDone("a request is open")
	// A long wait is still a wait, and the provider may call itself active in it.
	act(builder, domain.ActivityWaitingInput, time.Hour)
	wantAsk("the approval has waited an hour", builder)
	act(builder, domain.ActivityActive, time.Second)
	wantAsk("the agent reads active with the approval open", builder)
	act(builder, domain.ActivityBlocked, time.Second)
	wantAsk("the agent reads blocked with the approval open", builder)
	act(builder, domain.ActivityWaitingInput, time.Second)
	answer(builderConv, "approval-1")
	want("a waiting state with nothing pending", taskStatusDone)

	ask(bossConv, "", domain.ActivityKindUserInput, "ao-ask-1")
	wantAsk("the orchestrator asked a question", boss)
	answer(bossConv, "ao-ask-1")

	ask(bossConv, "", domain.ActivityKindUserInput, domain.DecisionCardRequestPrefix+"call")
	want("a decision card is open", taskStatusDone)
	answer(bossConv, domain.DecisionCardRequestPrefix+"call")

	// A request the dead or not yet attached controller left cannot be answered.
	ask(builderConv, "", domain.ActivityKindApproval, "approval-2")
	act(builder, domain.ActivityExited, 0)
	want("its agent died with a request open", taskStatusDone)
	act(builder, domain.ActivityWaitingInput, time.Second)
	attaching[builder.ID] = true
	want("the service restarted with a request open", taskStatusRunning)
	delete(attaching, builder.ID)
	answer(builderConv, "approval-2")
	act(builder, domain.ActivityIdle, 0)

	// The goal's own turn can end with its question still open.
	ask(bossConv, "", domain.ActivityKindUserInput, "ao-ask-2")
	act(boss, domain.ActivityWaitingInput, time.Minute)
	wantAsk("the goal's turn ended with a question open", boss)
	must(store.FailPendingInputs(ctx, bossConv.ID, "", start))
	want("the question was withdrawn", taskStatusDone)

	// The answer reaches the agent as its next message.
	ask(bossConv, "", domain.ActivityKindUserInput, "ao-ask-3")
	wantAsk("the goal's turn left another question", boss)
	// The times here are all within one second, and still say which came first.
	turn(boss, bossConv, "soon")
	completed("soon")
	wantAsk("a later turn started in the same second", boss)
	// Other work running in the chat does not hide the question.
	turn(boss, bossConv, "meanwhile")
	act(boss, domain.ActivityActive, time.Second)
	wantAsk("another turn runs with the goal's question open", boss)
	waited, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", string(boss.ID)+":goal", "--until", "done", "--json")
	if got := taskJSON(t, waited); got.Status != taskStatusNeedsInput || ExitCode(err) != taskExitNeedsInput {
		t.Errorf("waiting while another turn runs: %s (%s), %v; want needs_input", got.Status, got.Reason, err)
	}
	ask(bossConv, "", domain.ActivityKindUserInput, "ao-ask-meanwhile")
	answer(bossConv, "ao-ask-3")
	want("only the running turn's question is open", taskStatusDone)
	answer(bossConv, "ao-ask-meanwhile")
	completed("meanwhile")
	// A worker's own running turn is the task's, and so is what it asks in it.
	turn(builder, builderConv, "aside")
	ask(builderConv, "", domain.ActivityKindUserInput, "ao-ask-aside")
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":goal", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusNeedsInput || ExitCode(err) != taskExitNeedsInput ||
		got.Fix != answerInSessionFix(string(builder.ID), string(boss.ID)+":goal") {
		t.Errorf("a worker asks while running other work: %s (%s; %s), %v; want needs_input naming %s", got.Status, got.Reason, got.Fix, err, builder.ID)
	}
	answer(builderConv, "ao-ask-aside")
	completed("aside")
	turn(boss, bossConv, "reply")
	completed("reply")
	act(boss, domain.ActivityIdle, 0)
	want("the question was answered and that turn ended", taskStatusDone)

	// Another task sent into the same chat asks: its question, not this goal's.
	turn(boss, bossConv, "b")
	ask(bossConv, "", domain.ActivityKindUserInput, "ao-ask-b")
	completed("b")
	want("a later task left a question open", taskStatusDone)
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":b", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusNeedsInput || ExitCode(err) != taskExitNeedsInput {
		t.Errorf("the task that asked: %s (%s), %v; want needs_input", got.Status, got.Reason, err)
	}
	// Its worker's request still counts beside that question.
	ask(builderConv, "", domain.ActivityKindApproval, "approval-5")
	wantAsk("a worker asks while a later task's question is open", builder)
	answer(builderConv, "approval-5")
	answer(bossConv, "ao-ask-b")

	// A task's turn fails with an approval open, which nothing then closes, and
	// its retry finishes the task.
	turn(boss, bossConv, "second")
	ask(bossConv, "provider-second", domain.ActivityKindApproval, "approval-4")
	must(store.SettleTurnByID(ctx, "second", domain.TurnStateFailed, "", start.Add(time.Minute)))
	turn(boss, bossConv, "second-again", "second")
	completed("second-again")
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":second", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusDone || err != nil {
		t.Errorf("a retried task with its failed attempt's approval pending: %s (%s), %v; want done", got.Status, got.Reason, err)
	}
	if pending, err := store.HasPendingConversationInteractions(ctx, bossConv.ID); err != nil || !pending {
		t.Errorf("the failed attempt's approval is pending = %v, %v; want it still pending", pending, err)
	}
	want("an earlier task beside that stale approval", taskStatusDone)

	act(boss, domain.ActivityActive, time.Second)
	want("the orchestrator was woken", taskStatusRunning)
	act(boss, domain.ActivityIdle, 0)
	want("its wake finished", taskStatusDone)

	act(builder, domain.ActivityActive, time.Second)
	want("a worker was woken", taskStatusRunning)
	act(builder, domain.ActivityBlocked, time.Second)
	want("the woken worker is blocked", taskStatusRunning)
	act(builder, domain.ActivityExited, 0)
	want("its agent died, and the job with it", taskStatusDone)

	// Nothing else ages a chat's "active".
	act(builder, domain.ActivityActive, 29*time.Minute)
	want("working for under half an hour", taskStatusRunning)
	act(builder, domain.ActivityActive, 30*time.Minute)
	want("working with no turn for half an hour", taskStatusDone)

	// After a restart the stored activity says nothing until the chat is back.
	act(builder, domain.ActivityIdle, 0)
	attaching[builder.ID] = true
	want("the service restarted", taskStatusRunning)
	delete(attaching, builder.ID)
	want("the chat attached again", taskStatusDone)

	// Work that a turn shows is that turn's, not this goal's.
	turn(boss, bossConv, "another")
	act(boss, domain.ActivityActive, time.Second)
	want("the orchestrator works on another turn", taskStatusDone)
	ask(bossConv, "", domain.ActivityKindApproval, "approval-3")
	want("the other turn asks for approval", taskStatusDone)
	answer(bossConv, "approval-3")
	completed("another")
	want("that turn ended and the orchestrator is still at work", taskStatusRunning)

	recordReadsDone("the orchestrator is at work")

	got, _, err := store.GetSession(ctx, boss.ID)
	must(err)
	got.IsTerminated = true
	must(store.UpdateSession(ctx, got))
	want("the session ended", taskStatusDone)
}

// An ask_user question is filed under no turn, also while one runs, so a worker's
// running turn does not show that it waits for the user.
func TestTaskNeedsInputWhileAWorkerAsksInItsRunningTurn(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	clock := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	tick := func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: clock}))
	turn := func(rec domain.SessionRecord, conv domain.ConversationRecord, id string) {
		t.Helper()
		msg := domain.ConversationMessage{ID: "message-" + id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: id}
		queueTaskMessage(t, store, rec, conv, msg, id, "", tick())
		must(store.MarkTurnDispatching(ctx, id))
		must(store.BindTurnToProvider(ctx, id, "provider-"+id, tick()))
	}
	completed := func(id string) {
		t.Helper()
		must(store.SettleTurnByID(ctx, id, domain.TurnStateCompleted, "", tick()))
	}
	ask := func(conv domain.ConversationRecord, providerTurn string, kind domain.ActivityKind, request string) {
		t.Helper()
		must(store.UpsertActivity(ctx, conv.ID, providerTurn, domain.ConversationActivity{
			ID: request, ProviderItemID: request, RequestID: request, Kind: kind,
			Status: domain.ActivityStatusPending, Summary: "Which first?", Detail: []byte(`{}`),
		}, tick()))
	}
	answer := func(conv domain.ConversationRecord, request, detail string) {
		t.Helper()
		must(store.ResolveApproval(ctx, conv.ID, request, detail, tick()))
	}

	boss, bossConv := newTaskChat(t, store, domain.KindOrchestrator, clock)
	worker, workerConv := newTaskChat(t, store, domain.KindWorker, clock)
	turn(boss, bossConv, "goal")
	must(store.UpsertActivity(ctx, bossConv.ID, "provider-goal", domain.ConversationActivity{
		ID: "spawn", ProviderItemID: "spawn", Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
		Summary: "spawn", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(worker.ID) + `"}`),
	}, tick()))
	turn(worker, workerConv, "work")
	serveTaskChats(t, cfg, store, func(domain.SessionRecord) bool { return false })

	task := string(boss.ID) + ":goal"
	want := func(step, status string) {
		t.Helper()
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", task, "--json")
		if got := taskJSON(t, out); got.Status != status {
			t.Errorf("%s: status = %s (%s), want %s", step, got.Status, got.Reason, status)
		}
	}
	// wantAsk holds for a single reading and for a caller that waits for the end.
	wantAsk := func(step string) {
		t.Helper()
		for _, args := range [][]string{{"status", task}, {"wait", task, "--until", "done", "--timeout", "10s"}} {
			out, _, err := executeCLI(t, fakeClockDeps(), append([]string{"task"}, append(args, "--json")...)...)
			got := taskJSON(t, out)
			if got.Status != taskStatusNeedsInput || ExitCode(err) != taskExitNeedsInput ||
				got.Reason != "worker "+string(worker.ID)+" is waiting for your answer or approval" ||
				got.Fix != answerInSessionFix(string(worker.ID), task) {
				t.Errorf("%s: task %s = %s (%s; %s), %v; want needs_input naming %s", step, args[0], got.Status, got.Reason, got.Fix, err, worker.ID)
			}
		}
	}

	want("the worker is at work", taskStatusRunning)
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-1")
	wantAsk("the worker asks while the orchestrator's turn runs")
	// Its call gives up after a while and the agent goes on, but the card stays open.
	must(store.UpsertActivity(ctx, workerConv.ID, "provider-work", domain.ConversationActivity{
		ID: "command", ProviderItemID: "command", Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusCompleted, Summary: "ls", Detail: []byte(`{}`),
	}, tick()))
	wantAsk("the worker went on with the question open")
	completed("goal")
	wantAsk("the orchestrator's turn ended")

	answer(workerConv, "ao-ask-1", `{"action":"accept"}`)
	want("the question was answered", taskStatusRunning)
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-2")
	wantAsk("the worker asks again")
	answer(workerConv, "ao-ask-2", `{"action":"cancel"}`)
	want("the question was dismissed", taskStatusRunning)
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-3")
	must(store.FailPendingInputs(ctx, workerConv.ID, "", tick()))
	want("the question expired", taskStatusRunning)
	ask(workerConv, "", domain.ActivityKindUserInput, domain.DecisionCardRequestPrefix+"call")
	want("the worker raised a decision call", taskStatusRunning)
	answer(workerConv, domain.DecisionCardRequestPrefix+"call", `{}`)

	// Left open by an earlier turn, it is not what the running one waits for.
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-4")
	completed("work")
	turn(worker, workerConv, "follow-up")
	want("an earlier turn's question is still open", taskStatusRunning)
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-5")
	wantAsk("the running turn asks beside it")
	answer(workerConv, "ao-ask-5", `{"action":"accept"}`)
	want("only the earlier turn's question is open", taskStatusRunning)
	completed("follow-up")
	want("no turn runs, so the earlier question is what is left", taskStatusNeedsInput)
	answer(workerConv, "ao-ask-4", `{"action":"accept"}`)

	turn(worker, workerConv, "last")
	ask(workerConv, "provider-last", domain.ActivityKindApproval, "approval-1")
	wantAsk("the running turn holds an approval")
	answer(workerConv, "approval-1", `{}`)

	// The turn that takes a late answer asks again, with a follow-up queued behind it.
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-6")
	completed("last")
	answer(workerConv, "ao-ask-6", `{"action":"accept"}`)
	queueTaskMessage(t, store, worker, workerConv, domain.ConversationMessage{
		ID: "message-reply", Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: "reply", ClientMessageID: ports.ChatInputAnswerPrefix + "ao-ask-6",
	}, "reply", "", tick())
	must(store.MarkTurnDispatching(ctx, "reply"))
	must(store.BindTurnToProvider(ctx, "reply", "provider-reply", tick()))
	queueTaskMessage(t, store, worker, workerConv, domain.ConversationMessage{
		ID: "message-queued", Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: "queued",
	}, "queued", "", tick())
	want("a follow-up waits behind the answer's turn", taskStatusRunning)
	ask(workerConv, "", domain.ActivityKindUserInput, "ao-ask-7")
	wantAsk("the answer's turn asks with a follow-up queued")
	completed("reply")
	want("that turn ended and the follow-up is next", taskStatusRunning)
	answer(workerConv, "ao-ask-7", `{"action":"accept"}`)
	must(store.MarkTurnDispatching(ctx, "queued"))
	must(store.BindTurnToProvider(ctx, "queued", "provider-queued", tick()))

	// The orchestrator's chat takes another task, which asks something itself.
	turn(boss, bossConv, "other")
	ask(bossConv, "", domain.ActivityKindUserInput, "ao-ask-other")
	want("another task asks while the worker is at work", taskStatusRunning)
	answer(bossConv, "ao-ask-other", `{"action":"accept"}`)
	completed("other")
	completed("queued")
	want("everyone finished", taskStatusDone)
}

// The session a task was sent to can ask in the task's running turn, and a worker
// can leave a question open at its end while others work on.
func TestTaskNeedsInputWhileItsOwnQuestionIsOpenAndWorkStillRuns(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	clock := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	tick := func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: clock}))
	turn := func(rec domain.SessionRecord, conv domain.ConversationRecord, id string) {
		t.Helper()
		queueTaskMessage(t, store, rec, conv, domain.ConversationMessage{
			ID: "message-" + id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: id,
		}, id, "", tick())
		must(store.MarkTurnDispatching(ctx, id))
		must(store.BindTurnToProvider(ctx, id, "provider-"+id, tick()))
	}
	settled := func(id string, state domain.TurnState) {
		t.Helper()
		must(store.SettleTurnByID(ctx, id, state, "", tick()))
	}
	ask := func(conv domain.ConversationRecord, request string) {
		t.Helper()
		must(store.UpsertActivity(ctx, conv.ID, "", domain.ConversationActivity{
			ID: request, ProviderItemID: request, RequestID: request, Kind: domain.ActivityKindUserInput,
			Status: domain.ActivityStatusPending, Summary: "Which first?", Detail: []byte(`{}`),
		}, tick()))
	}
	answer := func(conv domain.ConversationRecord, request string) {
		t.Helper()
		must(store.ResolveApproval(ctx, conv.ID, request, `{"action":"accept"}`, tick()))
	}

	boss, bossConv := newTaskChat(t, store, domain.KindOrchestrator, clock)
	first, firstConv := newTaskChat(t, store, domain.KindWorker, clock)
	second, secondConv := newTaskChat(t, store, domain.KindWorker, clock)
	turn(boss, bossConv, "goal")
	for _, worker := range []domain.SessionRecord{first, second} {
		must(store.UpsertActivity(ctx, bossConv.ID, "provider-goal", domain.ConversationActivity{
			ID: "spawn-" + string(worker.ID), ProviderItemID: "spawn-" + string(worker.ID), Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
			Summary: "spawn", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(worker.ID) + `"}`),
		}, tick()))
	}
	turn(first, firstConv, "first-work")
	turn(second, secondConv, "second-work")
	serveTaskChats(t, cfg, store, func(domain.SessionRecord) bool { return false })

	goal, direct := string(boss.ID)+":goal", string(first.ID)
	want := func(step, task, status string) {
		t.Helper()
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", task, "--json")
		if got := taskJSON(t, out); got.Status != status {
			t.Errorf("%s: %s = %s (%s), want %s", step, task, got.Status, got.Reason, status)
		}
	}
	// wantAsk holds for a single reading and for a caller that waits for the end.
	wantAsk := func(step, task string, asking domain.SessionRecord) {
		t.Helper()
		for _, args := range [][]string{{"status", task}, {"wait", task, "--until", "done", "--timeout", "10s"}} {
			out, _, err := executeCLI(t, fakeClockDeps(), append([]string{"task"}, append(args, "--json")...)...)
			got := taskJSON(t, out)
			if got.Status != taskStatusNeedsInput || ExitCode(err) != taskExitNeedsInput || got.Reason != taskReasonAsking ||
				got.Fix != answerInSessionFix(string(asking.ID), task) {
				t.Errorf("%s: task %s %s = %s (%s; %s), %v; want needs_input naming %s", step, args[0], task, got.Status, got.Reason, got.Fix, err, asking.ID)
			}
		}
	}

	want("everyone is at work", goal, taskStatusRunning)
	ask(bossConv, "ao-ask-goal")
	wantAsk("the orchestrator asks in the task's running turn", goal, boss)
	settled("goal", domain.TurnStateCompleted)
	wantAsk("its turn ended with the question open and its workers at work", goal, boss)
	answer(bossConv, "ao-ask-goal")
	want("the question was answered", goal, taskStatusRunning)

	want("a task sent straight to a worker", direct, taskStatusRunning)
	ask(firstConv, "ao-ask-first")
	wantAsk("that worker asks in the task's running turn", direct, first)
	settled("first-work", domain.TurnStateCompleted)
	wantAsk("that worker finished with its question open", direct, first)
	wantAsk("one worker finished with its question open, another is at work", goal, first)

	// Work the first worker was given since is not what its question holds up.
	turn(first, firstConv, "first-again")
	want("the worker that asked is at work again", goal, taskStatusRunning)
	settled("first-again", domain.TurnStateCompleted)
	wantAsk("it finished that work too", goal, first)
	answer(firstConv, "ao-ask-first")
	want("nothing is open", goal, taskStatusRunning)

	// Another task's question in the same chat is not this one's.
	turn(boss, bossConv, "other")
	ask(bossConv, "ao-ask-other")
	want("another task asks in the chat", goal, taskStatusRunning)
	wantAsk("the other task", string(boss.ID)+":other", boss)
	answer(bossConv, "ao-ask-other")
	settled("other", domain.TurnStateCompleted)

	// A goal sent into a running turn does not take the question asked before it.
	turn(boss, bossConv, "taker")
	ask(bossConv, "ao-ask-before")
	queueTaskMessage(t, store, boss, bossConv, domain.ConversationMessage{
		ID: "message-sent-now", Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: "sent-now",
	}, "sent-now", "", tick())
	must(store.UpsertActivity(ctx, bossConv.ID, "provider-taker", domain.ConversationActivity{
		ID: "steer-sent-now", ProviderItemID: "steer-sent-now", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted,
		Summary: "steer", Detail: []byte(`{"event":"steer","sourceTurnId":"sent-now"}`),
	}, tick()))
	settled("sent-now", domain.TurnStateCompleted)
	// So does one that waited in the queue until another agent's steer took it along.
	queueTaskMessage(t, store, boss, bossConv, domain.ConversationMessage{
		ID: "message-taken-along", Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: "taken-along",
	}, "taken-along", "", tick())
	_, err := store.ClaimQueuedBatch(ctx, bossConv.ID, false, 0, tick())
	must(err)
	must(store.UpsertActivity(ctx, bossConv.ID, "provider-taker", domain.ConversationActivity{
		ID: "steer-batch", ProviderItemID: "steer-batch", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted,
		Summary: "steer", Detail: []byte(`{"event":"steer"}`),
	}, tick()))
	must(store.MarkQueuedBatchStarted(ctx, bossConv.ID, []string{"taken-along"}, tick()))
	must(store.CompleteQueuedBatch(ctx, bossConv.ID, []string{"taken-along"}, "provider-taker", "steer-batch", tick()))
	takenIn := []string{string(boss.ID) + ":sent-now", string(boss.ID) + ":taken-along"}
	wantAsk("the turn asked before it took in other goals", string(boss.ID)+":taker", boss)
	for _, taken := range takenIn {
		want("a goal it took in", taken, taskStatusRunning)
	}
	ask(bossConv, "ao-ask-after")
	for _, taken := range takenIn {
		wantAsk("the turn asks again", taken, boss)
	}
	answer(bossConv, "ao-ask-after")
	settled("taker", domain.TurnStateCompleted)
	for _, taken := range takenIn {
		want("the turn ended with the earlier question open", taken, taskStatusDone)
	}
	answer(bossConv, "ao-ask-before")

	// A failure stands, whatever the finished worker left open.
	ask(firstConv, "ao-ask-late")
	settled("second-work", domain.TurnStateFailed)
	want("a worker failed beside an open question", goal, taskStatusFailed)
}

// oneTurnAgent is a chat agent that takes a message and stays at work on it.
type oneTurnAgent struct {
	ports.ChatConversation
	events chan ports.ChatEvent
	close  func()
}

func (a oneTurnAgent) Driver(domain.AgentHarness) (ports.ChatDriver, error) { return a, nil }
func (a oneTurnAgent) SupportsChat(domain.AgentHarness) bool                { return true }
func (a oneTurnAgent) Harness() domain.AgentHarness                         { return domain.HarnessClaudeCode }
func (a oneTurnAgent) Probe(context.Context) (ports.ChatCapabilities, error) {
	return a.Capabilities(), nil
}
func (a oneTurnAgent) Start(context.Context, ports.ChatStartConfig) (ports.ChatConversation, error) {
	return a, nil
}
func (a oneTurnAgent) Resume(context.Context, ports.ChatResumeConfig) (ports.ChatConversation, error) {
	return a, nil
}
func (a oneTurnAgent) ProviderConversationID() string { return "thread" }
func (a oneTurnAgent) Capabilities() ports.ChatCapabilities {
	return ports.ChatCapabilities{
		ports.ChatCapabilityStreaming: true, ports.ChatCapabilityInterrupt: true,
		ports.ChatCapabilityApprovals: true, ports.ChatCapabilityResume: true,
	}
}
func (a oneTurnAgent) SendTurn(context.Context, ports.ChatUserMessage) (ports.ChatTurnRef, error) {
	a.events <- ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-goal"}
	return ports.ChatTurnRef{ProviderTurnID: "provider-goal"}, nil
}
func (a oneTurnAgent) Events() <-chan ports.ChatEvent { return a.events }
func (a oneTurnAgent) Close() error {
	a.close()
	return nil
}

// The question and its answer go through the routes ask_user and the app use.
func TestTaskNeedsInputWhileItsAgentAsksThroughTheAskRoute(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	now := time.Now().UTC()
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	boss, conv := newTaskChat(t, store, domain.KindOrchestrator, now)
	if _, err := store.SetSessionProvisionState(ctx, boss.ID, domain.SessionProvisionReady, "", now); err != nil {
		t.Fatal(err)
	}
	events := make(chan ports.ChatEvent, 8)
	chats := newTaskChatService(store, oneTurnAgent{events: events, close: sync.OnceFunc(func() { close(events) })})
	if _, err := chats.Start(ctx, chatsvc.StartConfig{SessionID: boss.ID, ProjectID: "repo", Harness: boss.Harness, WorkspacePath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chats.Stop(context.Background(), boss.ID) })
	router := serveTaskChatService(t, cfg, store, chats, func(domain.SessionRecord) bool { return false })
	goal, err := chats.Send(ctx, boss.ID, ports.ChatUserMessage{Text: "goal", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatal(err)
	}

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+string(boss.ID)+"/conversation/"+path, strings.NewReader(body)))
		return rec
	}
	until := func(step, status string) {
		t.Helper()
		var got taskResult
		for range 50 {
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":"+goal.ID, "--json")
			if got = taskJSON(t, out); got.Status == status {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s: status = %s (%s), want %s", step, got.Status, got.Reason, status)
	}

	until("the agent works on the goal", taskStatusRunning)
	asked := make(chan *httptest.ResponseRecorder, 1)
	go func() { asked <- post("questions", `{"questions":[{"question":"Which first?"}]}`) }()
	until("the agent asks", taskStatusNeedsInput)

	shown, err := store.LoadConversationSnapshot(ctx, conv.ID)
	if err != nil || len(shown.Activities) != 1 {
		t.Fatalf("the chat shows %+v, %v; want the one question", shown.Activities, err)
	}
	if rec := post("inputs/"+shown.Activities[0].RequestID+"/resolve", `{"action":"accept","content":{"question_0":"Tests"}}`); rec.Code >= http.StatusBadRequest {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
	if rec := <-asked; !strings.Contains(rec.Body.String(), "Tests") {
		t.Fatalf("the agent got %d %s, want the answer", rec.Code, rec.Body)
	}
	until("the question was answered", taskStatusRunning)
}

// A read of the open questions that fails is named, and is no end of the task.
func TestTaskStaysRunningWhenItsOwnQuestionsCannotBeRead(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"running"}`, "", "", "")
	broken := func(context.Context, []string) (domain.TurnlessWork, error) {
		return domain.TurnlessWork{}, errors.New("database is locked")
	}
	got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "t1", nil, nil, broken)
	if err != nil || got.Status != taskStatusRunning || !strings.Contains(got.Reason, "database is locked") {
		t.Fatalf("status = %s (%s), %v; want running with the failed read named", got.Status, got.Reason, err)
	}
}

// A worker whose open questions cannot be read may be waiting for the user.
func TestTaskNamesAWorkerWhoseQuestionsCannotBeRead(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
	d.set("GET /api/v1/sessions/repo-w1/conversation", 200, `{"turns":[{"id":"w1","state":"running"}]}`)
	broken := func(context.Context, []string) (domain.TurnlessWork, error) {
		return domain.TurnlessWork{}, errors.New("database is locked")
	}
	got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "t1", nil, nil, broken)
	if err != nil || got.Status != taskStatusRunning || !strings.Contains(got.Reason, "repo-w1 (could not be read: database is locked)") {
		t.Fatalf("status = %s (%s), %v; want running with the failed read named", got.Status, got.Reason, err)
	}
}

// startsWorkers answers each start with the worker it is given.
type startsWorkers struct {
	*sessionmanager.Manager
	worker domain.SessionRecord
	jobs   map[domain.SessionID][]ports.ChatBackgroundTask
}

func (m *startsWorkers) Spawn(context.Context, ports.SpawnConfig) (domain.SessionRecord, int, int, error) {
	return m.worker, 0, 0, nil
}

// reportsJobs is the chat service of agents that report these background jobs.
type reportsJobs struct {
	*chatsvc.Service
	jobs map[domain.SessionID][]ports.ChatBackgroundTask
}

func (s reportsJobs) BackgroundTasks(_ context.Context, id domain.SessionID) (chatsvc.BackgroundTaskSnapshot, error) {
	return chatsvc.BackgroundTaskSnapshot{SessionID: id, Availability: "ready", Tasks: s.jobs[id]}, nil
}

// goalReads reads goals and workers as the daemon's swarm record does.
type goalReads struct{ root http.Handler }

func (r goalReads) read(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error) {
	return daemonTaskStatus(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil), r.root, string(session), turn, nil, nil, nil)
}

func (r goalReads) Goal(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error) {
	return r.read(ctx, session, turn)
}

func (r goalReads) Worker(ctx context.Context, session domain.SessionID) (domain.TaskStatus, error) {
	return r.read(domain.WithWorkerRead(ctx), session, "")
}

// An orchestrator woken by its own background job starts a worker with no turn
// running. The worker is the task's whose turn started last.
func TestAWorkerStartedWithNoTurnCountsForTheTurnBeforeIt(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	clock := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	tick := func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: clock}))
	manager := &startsWorkers{Manager: &sessionmanager.Manager{}, jobs: map[domain.SessionID][]ports.ChatBackgroundTask{}}
	boss, bossConv := newTaskChat(t, store, domain.KindOrchestrator, clock)

	run := func(rec domain.SessionRecord, conv domain.ConversationRecord, id, clientMessageID string) {
		t.Helper()
		msg := domain.ConversationMessage{ID: "message-" + id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: id, ClientMessageID: clientMessageID}
		queueTaskMessage(t, store, rec, conv, msg, id, "", tick())
		must(store.MarkTurnDispatching(ctx, id))
		must(store.BindTurnToProvider(ctx, id, "provider-"+id, tick()))
	}
	goal := func(id string) {
		t.Helper()
		run(boss, bossConv, id, domain.GoalMessageIDPrefix+id)
	}
	completed := func(id string) {
		t.Helper()
		must(store.SettleTurnByID(ctx, id, domain.TurnStateCompleted, "", tick()))
	}
	// start runs `ao spawn` in the shell of from, whose new worker is at work on turn.
	start := func(turn, from string, env ...string) string {
		t.Helper()
		worker, conv := newTaskChat(t, store, domain.KindWorker, tick())
		manager.worker = worker
		manager.worker.ProvisionState = domain.SessionProvisionReady
		clearCallerEnv(t)
		t.Setenv("AO_SESSION_ID", from)
		for _, name := range env {
			t.Setenv(name, "1")
		}
		_, stderr, err := executeCLI(t, fakeClockDeps(), "spawn", "--project", "repo", "--agent", "claude-code", "--name", turn, "--prompt", turn, "--skip-agent-check")
		clearCallerEnv(t)
		t.Setenv("AO_SESSION_ID", "")
		if err != nil {
			t.Fatalf("ao spawn: %v %s", err, stderr)
		}
		run(worker, conv, turn, "")
		return string(worker.ID)
	}

	router := serveTaskChats(t, cfg, store, func(domain.SessionRecord) bool { return false }, manager)
	record := swarmsvc.New(swarmsvc.Deps{Store: store, Reader: goalReads{router}, Now: func() time.Time { return clock }})
	want := func(step, goal, status string, workers ...string) {
		t.Helper()
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":"+goal, "--json")
		got := taskJSON(t, out)
		if sessions := append([]string{string(boss.ID)}, workers...); got.Status != status || !slices.Equal(got.SessionIDs, sessions) {
			t.Errorf("%s: goal %s = %s (%s) with %v, want %s with %v", step, goal, got.Status, got.Reason, got.SessionIDs, status, sessions)
		}
		tick()
		must(record.Sweep(ctx))
		page, err := record.List(ctx, "", domain.SwarmFilter{}, "")
		must(err)
		i := slices.IndexFunc(page.Swarms, func(swarm domain.Swarm) bool { return swarm.TurnID == goal })
		if i < 0 {
			t.Fatalf("%s: goal %s has no swarm record", step, goal)
		}
		var listed []string
		for _, worker := range page.Swarms[i].Workers {
			listed = append(listed, string(worker.SessionID))
		}
		if !slices.Equal(listed, workers) {
			t.Errorf("%s: the swarm record of %s has %v, want %v", step, goal, listed, workers)
		}
	}

	act := func(state domain.ActivityState) {
		t.Helper()
		got, _, err := store.GetSession(ctx, boss.ID)
		must(err)
		got.Activity = domain.Activity{State: state, LastActivityAt: time.Now().UTC()}
		must(store.UpdateSession(ctx, got))
	}

	early := start("early-work", string(boss.ID))
	goal("goal")
	completed("goal")
	act(domain.ActivityActive)
	want("the orchestrator was woken", "goal", taskStatusRunning)

	// The orchestrator's own shell tab is a person's, though it names the session.
	start("person-work", string(boss.ID), caller.ShellTerminalEnv)
	start("other-work", early)
	want("starts it did not send itself", "goal", taskStatusRunning)

	woken := start("woken-work", string(boss.ID))
	act(domain.ActivityIdle)
	want("the woken orchestrator's worker is at work", "goal", taskStatusRunning, woken)

	goal("later")
	inTurn := start("later-work", string(boss.ID))
	completed("later")
	after := start("after-work", string(boss.ID))
	want("a worker started after a later goal", "later", taskStatusRunning, inTurn, after)
	want("the earlier goal", "goal", taskStatusRunning, woken)
	completed("woken-work")
	want("its worker finished", "goal", taskStatusDone, woken)

	// passes sweeps as often as the daemon does, and reads the record's state at the end.
	passes := func(step string, d time.Duration, state domain.SwarmState) {
		t.Helper()
		for end := clock.Add(d); clock.Before(end); {
			clock = clock.Add(2 * time.Second)
			must(record.Sweep(ctx))
		}
		page, err := record.List(ctx, "", domain.SwarmFilter{}, "")
		must(err)
		i := slices.IndexFunc(page.Swarms, func(swarm domain.Swarm) bool { return swarm.TurnID == "last" })
		if i < 0 || page.Swarms[i].State != state {
			t.Errorf("%s: the swarm records are %+v, want the last goal's %s", step, page.Swarms, state)
		}
	}
	// A job the agent reports holds the task and its record open until it wakes the agent.
	goal("last")
	manager.jobs[boss.ID] = []ports.ChatBackgroundTask{{ID: "tests", Kind: "shell", Description: "npm test", State: "running"}}
	completed("last")
	passes("the job runs on", time.Minute, domain.SwarmOpen)
	want("the job runs on", "last", taskStatusRunning)
	endedAt := time.Now().UTC()
	manager.jobs[boss.ID] = []ports.ChatBackgroundTask{{ID: "tests", Kind: "shell", Description: "npm test", State: "completed", EndedAt: &endedAt}}
	passes("the job ended", 2*time.Second, domain.SwarmOpen)
	act(domain.ActivityActive)
	passes("it woke the agent", time.Minute, domain.SwarmOpen)
	delete(manager.jobs, boss.ID)
	late := start("late-work", string(boss.ID))
	act(domain.ActivityIdle)
	want("the agent started a worker", "last", taskStatusRunning, late)
	passes("the worker is at work", time.Minute, domain.SwarmOpen)
	completed("late-work")
	want("the late worker finished", "last", taskStatusDone, late)
	passes("the late worker finished", 10*time.Second, domain.SwarmDone)
}

// A goal's message that a running turn took along never ran by itself. A worker
// queued after that turn ended counts for the turn, and so for both goals.
func TestAWorkerQueuedOnAWakeCountsForTheTurnThatTookTheMessage(t *testing.T) {
	ctx := context.Background()
	w := newDeletedWorkers(t)
	queueTaskMessage(t, w.store, w.boss, w.goalIn, domain.ConversationMessage{
		ID: "message-second", Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: "second",
	}, "second", "", w.tick())
	_, err := w.store.ClaimQueuedBatch(ctx, w.goalIn.ID, false, 0, w.tick())
	w.must(err)
	w.must(w.store.UpsertActivity(ctx, w.goalIn.ID, "provider-goal", domain.ConversationActivity{
		ID: "steer", ProviderItemID: "steer", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted,
		Summary: "steer", Detail: []byte(`{"event":"steer"}`),
	}, w.tick()))
	w.must(w.store.MarkQueuedBatchStarted(ctx, w.goalIn.ID, []string{"second"}, w.tick()))
	w.must(w.store.CompleteQueuedBatch(ctx, w.goalIn.ID, []string{"second"}, "provider-goal", "steer", w.tick()))
	w.settle("goal", domain.TurnStateCompleted, "")

	want := func(status string) {
		t.Helper()
		for _, goal := range []string{"goal", "second"} {
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(w.boss.ID)+":"+goal, "--json")
			if got := taskJSON(t, out); got.Status != status {
				t.Errorf("%s = %s (%s), want %s", goal, got.Status, got.Reason, status)
			}
		}
	}
	want(taskStatusDone)
	t.Setenv("AO_SESSION_ID", string(w.boss.ID))
	_, stderr, err := executeCLI(t, fakeClockDeps(), "spawn", "--queue", "--project", "repo", "--agent", "claude-code", "--name", "more", "--prompt", "more", "--skip-agent-check")
	clearCallerEnv(t)
	if err != nil {
		t.Fatalf("ao spawn --queue: %v %s", err, stderr)
	}
	want(taskStatusRunning)
}

// Between a background job's end and the work it wakes nothing shows, so a job
// that has only just ended still counts.
func TestTaskStatusWaitsOutAJobThatJustEnded(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
	quiet := func(context.Context, []string) (domain.TurnlessWork, error) { return domain.TurnlessWork{}, nil }
	read := func(endedAgo time.Duration, turnless domain.TurnlessWorkReader) domain.TaskStatus {
		t.Helper()
		d.set("GET /api/v1/sessions/repo-w1/background-tasks", 200, `{"tasks":[{"description":"npm test","state":"completed","endedAt":"`+
			time.Now().UTC().Add(-endedAgo).Format(time.RFC3339Nano)+`"}]}`)
		got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "t1", nil, nil, turnless)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(time.Second, quiet); got.Status != taskStatusRunning || got.Reason != "the agent is working on it" {
		t.Errorf("a job that ended a second ago: %s (%s), want running", got.Status, got.Reason)
	}
	if got := read(domain.WakeGrace+time.Second, quiet); got.Status != taskStatusDone {
		t.Errorf("a job that ended past the wake window: %s (%s), want done", got.Status, got.Reason)
	}
	// The swarm record waits out this window with its own two readings.
	if got := read(time.Second, nil); got.Status != taskStatusDone {
		t.Errorf("the record's read of a job that ended a second ago: %s (%s), want done", got.Status, got.Reason)
	}
}

// An unread session is not a finished one.
func TestTaskStatusFailsWhenItCannotTellWhoIsAtWork(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
	broken := func(context.Context, []string) (domain.TurnlessWork, error) {
		return domain.TurnlessWork{}, errors.New("database is locked")
	}
	_, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "t1", nil, nil, broken)
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("err = %v", err)
	}
}
