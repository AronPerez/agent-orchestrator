package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// A question answered after its turn ended reaches the agent as a new message,
// whose turn is part of the goal that asked.
func TestTaskStatusCountsTheTurnALateAnswerStarts(t *testing.T) {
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

	// The chat API gives whole seconds, so each turn and question has its own.
	clock := start
	tick := func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	chat := func(kind domain.SessionKind) (domain.SessionRecord, domain.ConversationRecord) {
		t.Helper()
		return newTaskChat(t, store, kind, start)
	}
	boss, bossConv := chat(domain.KindOrchestrator)
	first, firstConv := chat(domain.KindWorker)
	second, secondConv := chat(domain.KindWorker)

	queue := func(rec domain.SessionRecord, conv domain.ConversationRecord, id, clientMessageID, retryOf string) {
		t.Helper()
		msg := domain.ConversationMessage{ID: "message-" + id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: id, ClientMessageID: clientMessageID}
		queueTaskMessage(t, store, rec, conv, msg, id, retryOf, start)
	}
	run := func(id string) {
		t.Helper()
		must(store.MarkTurnDispatching(ctx, id))
		must(store.BindTurnToProvider(ctx, id, "provider-"+id, tick()))
	}
	turn := func(rec domain.SessionRecord, conv domain.ConversationRecord, id string) {
		t.Helper()
		queue(rec, conv, id, "", "")
		run(id)
	}
	settle := func(id string, state domain.TurnState) {
		t.Helper()
		must(store.SettleTurnByID(ctx, id, state, "", start.Add(time.Minute)))
	}
	completed := func(id string) { settle(id, domain.TurnStateCompleted) }
	spawn := func(providerTurn string, worker domain.SessionRecord) {
		t.Helper()
		id := "spawn-" + string(worker.ID)
		must(store.UpsertActivity(ctx, bossConv.ID, providerTurn, domain.ConversationActivity{
			ID: id, ProviderItemID: id, Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
			Summary: "spawn", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(worker.ID) + `"}`),
		}, start))
	}
	// ask leaves a question pending, under a provider turn or, as ask_user does, none.
	ask := func(providerTurn, request string) {
		t.Helper()
		must(store.UpsertActivity(ctx, bossConv.ID, providerTurn, domain.ConversationActivity{
			ID: request, ProviderItemID: request, RequestID: request, Kind: domain.ActivityKindUserInput,
			Status: domain.ActivityStatusPending, Summary: "which one", Detail: []byte(`{}`),
		}, tick()))
	}
	// reply answers a question too late for the call that asked, so the answer
	// is queued as the next message.
	reply := func(request, id string, attempt int) {
		t.Helper()
		must(store.ResolveApproval(ctx, bossConv.ID, request, `{"action":"accept"}`, start))
		msg := (&ports.ChatInputAnswerMessage{Text: "that one", Attempt: attempt}).UserMessage(request)
		queue(boss, bossConv, id, msg.ClientMessageID, "")
	}

	router := serveTaskChats(t, cfg, store, func(domain.SessionRecord) bool { return false })

	want := func(step, goal, status string) taskResult {
		t.Helper()
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID)+":"+goal, "--json")
		got := taskJSON(t, out)
		if got.Status != status {
			t.Errorf("%s: goal %s = %s (%s), want %s", step, goal, got.Status, got.Reason, status)
		}
		return got
	}
	// record is what the swarm record reads, with no turnless reader.
	record := func(goal string) domain.TaskStatus {
		t.Helper()
		bare := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+string(boss.ID)+"/task", nil)
		got, err := daemonTaskStatus(bare, router, string(boss.ID), goal, nil, nil, nil)
		must(err)
		return got
	}

	ask("", "ao-ask-early")
	turn(boss, bossConv, "goal")
	spawn("provider-goal", first)
	turn(first, firstConv, "work")
	completed("work")
	ask("", "ao-ask-1")
	completed("goal")
	want("its question is open", "goal", taskStatusNeedsInput)

	reply("ao-ask-1", "answer", 0)
	want("the answer waits for its turn", "goal", taskStatusQueued)
	run("answer")
	want("the orchestrator acts on the answer", "goal", taskStatusRunning)
	if got := record("goal"); got.Status != taskStatusRunning || !slices.Contains(got.Turns, "answer") {
		t.Errorf("the record's read while the answer is acted on = %+v, want running with its turn", got)
	}
	spawn("provider-answer", second)
	turn(second, secondConv, "more")
	// Read by the session alone, the answer's turn is no goal of its own.
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(boss.ID), "--json")
	if got := taskJSON(t, out); !slices.Contains(got.SessionIDs, string(first.ID)) {
		t.Errorf("the session's latest task has %v, want the goal's own worker too", got.SessionIDs)
	}
	// Without the status route the CLI picks the latest goal itself.
	local := &commandContext{deps: Deps{Now: time.Now}, local: &localDaemon{caller: httptest.NewRequest(http.MethodGet, "/", nil), root: router}}
	if got := local.observeTask(ctx, taskID{session: string(boss.ID), latest: true}).result; !slices.Contains(got.SessionIDs, string(first.ID)) {
		t.Errorf("the latest task read in the CLI has %v (%s), want the goal's own worker too", got.SessionIDs, got.Reason)
	}
	if got := record("latest"); got.TaskID != string(boss.ID)+":goal" {
		t.Errorf("the session's latest task = %s, want the goal that asked", got.TaskID)
	}
	must(store.AppendAssistantDelta(ctx, bossConv.ID, "said", "provider-answer", "Shipped that one.", "message-said", start))
	completed("answer")
	want("the worker the answer started is at work", "goal", taskStatusRunning)
	completed("more")
	want("everything the answer started is done", "goal", taskStatusDone)
	if got := record("goal"); got.Status != taskStatusDone || got.Reply != "Shipped that one." || !slices.Contains(got.SessionIDs, string(second.ID)) {
		t.Errorf("the record's read after the answer = %+v, want done with its reply and its worker", got)
	}

	reply("ao-ask-early", "early", 0)
	run("early")
	want("a question asked before the goal is answered", "goal", taskStatusDone)
	completed("early")

	turn(boss, bossConv, "b")
	ask("", "ao-ask-b")
	completed("b")
	reply("ao-ask-b", "answer-b", 0)
	run("answer-b")
	want("a later goal's answer", "goal", taskStatusDone)
	want("its own answer", "b", taskStatusRunning)
	completed("answer-b")

	turn(boss, bossConv, "c")
	ask("", "ao-ask-c")
	completed("c")
	reply("ao-ask-c", "answer-c", 0)
	run("answer-c")
	settle("answer-c", domain.TurnStateFailed)
	want("the answer's turn failed", "c", taskStatusFailed)
	queue(boss, bossConv, "answer-c-again", "", "answer-c")
	run("answer-c-again")
	want("the answer's turn is retried", "c", taskStatusRunning)
	ask("", "ao-ask-c2")
	completed("answer-c-again")
	want("the retry asked another question", "c", taskStatusNeedsInput)
	reply("ao-ask-c2", "answer-c2", 0)
	run("answer-c2")
	want("that one is answered late too", "c", taskStatusRunning)
	completed("answer-c2")
	want("the retry finished", "c", taskStatusDone)

	// An agent's own question is held by its turn, and may be sent again.
	// Its turn says who asked, even when the question shows after the next began.
	turn(boss, bossConv, "d")
	completed("d")
	turn(boss, bossConv, "after-d")
	ask("provider-d", "codex-question")
	completed("after-d")
	reply("codex-question", "answer-d", 1)
	run("answer-d")
	want("an agent's own question is answered late", "d", taskStatusRunning)
	want("the task after it", "after-d", taskStatusDone)
	completed("answer-d")

	turn(boss, bossConv, "e")
	ask("", "ao-ask-e")
	completed("e")
	reply("ao-ask-e", "answer-e", 0)
	settle("answer-e", domain.TurnStateCancelled)
	want("the queued answer was withdrawn", "e", taskStatusDone)

	// A goal sent into a running turn does not take the question asked before it.
	turn(boss, bossConv, "f")
	ask("", "ao-ask-f")
	queue(boss, bossConv, "g", "", "")
	must(store.UpsertActivity(ctx, bossConv.ID, "provider-f", domain.ConversationActivity{
		ID: "steer-g", ProviderItemID: "steer-g", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted,
		Summary: "steer", Detail: []byte(`{"event":"steer","sourceTurnId":"g"}`),
	}, start))
	completed("g")
	completed("f")
	reply("ao-ask-f", "answer-f", 0)
	run("answer-f")
	want("the goal that asked", "f", taskStatusRunning)
	want("the goal sent into its turn", "g", taskStatusDone)
}
