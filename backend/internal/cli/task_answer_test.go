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
	// askIn leaves a question pending, under a provider turn or, as ask_user does, none.
	askIn := func(conv domain.ConversationRecord, providerTurn, request string) {
		t.Helper()
		must(store.UpsertActivity(ctx, conv.ID, providerTurn, domain.ConversationActivity{
			ID: request, ProviderItemID: request, RequestID: request, Kind: domain.ActivityKindUserInput,
			Status: domain.ActivityStatusPending, Summary: "which one", Detail: []byte(`{}`),
		}, tick()))
	}
	// replyIn answers a question too late for the call that asked, so the answer
	// is queued as the next message.
	replyIn := func(rec domain.SessionRecord, conv domain.ConversationRecord, request, id string, attempt int) {
		t.Helper()
		must(store.ResolveApproval(ctx, conv.ID, request, `{"action":"accept"}`, start))
		msg := (&ports.ChatInputAnswerMessage{Text: "that one", Attempt: attempt}).UserMessage(request)
		queue(rec, conv, id, msg.ClientMessageID, "")
	}
	ask := func(providerTurn, request string) {
		t.Helper()
		askIn(bossConv, providerTurn, request)
	}
	reply := func(request, id string, attempt int) {
		t.Helper()
		replyIn(boss, bossConv, request, id, attempt)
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
	// ledger holds the team requests, as the daemon hands them to a status read.
	var ledger domain.StaffingReader
	// record is what the swarm record reads, with no turnless reader.
	record := func(goal string) domain.TaskStatus {
		t.Helper()
		bare := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+string(boss.ID)+"/task", nil)
		got, err := daemonTaskStatus(bare, router, string(boss.ID), goal, ledger, nil, nil)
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
	completed("answer-f")

	// A question asked inside an answer's turn is still the same goal's.
	turn(boss, bossConv, "h")
	ask("", "ao-ask-h")
	completed("h")
	reply("ao-ask-h", "answer-h", 0)
	run("answer-h")
	ask("", "ao-ask-h2")
	completed("answer-h")
	want("the answer's turn asked again", "h", taskStatusNeedsInput)
	reply("ao-ask-h2", "answer-h2", 0)
	run("answer-h2")
	want("the second answer is acted on", "h", taskStatusRunning)
	completed("answer-h2")

	// A woken agent asks after other work ran: that is not this goal's question.
	turn(boss, bossConv, "unrelated")
	completed("unrelated")
	ask("", "ao-ask-woken")
	want("a woken question after other work", "h", taskStatusDone)
	reply("ao-ask-woken", "answer-woken", 0)
	run("answer-woken")
	want("its late answer", "h", taskStatusDone)
	completed("answer-woken")

	// latest reads a session by its id alone, as the status route and then the
	// CLI by itself pick its task.
	latest := func(step string, rec domain.SessionRecord, goal, status string) {
		t.Helper()
		bare := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+string(rec.ID)+"/task", nil)
		got, err := daemonTaskStatus(bare, router, string(rec.ID), "latest", ledger, nil, nil)
		must(err)
		if got.TaskID != string(rec.ID)+":"+goal || got.Status != status {
			t.Errorf("%s: latest task = %s %s (%s), want %s of %s", step, got.TaskID, got.Status, got.Reason, status, goal)
		}
		local.ledger = ledger
		if own := local.observeTask(ctx, taskID{session: string(rec.ID), latest: true}).result; own.Status != status {
			t.Errorf("%s: latest task read in the CLI = %s (%s), want %s", step, own.Status, own.Reason, status)
		}
	}

	// A follow-up turn between a worker's question and its answer hides neither.
	turn(first, firstConv, "asked")
	askIn(firstConv, "", "ao-ask-worker")
	completed("asked")
	turn(first, firstConv, "follow-up")
	completed("follow-up")
	replyIn(first, firstConv, "ao-ask-worker", "answer-worker", 0)
	latest("a worker's answer waits", first, "asked", taskStatusQueued)
	want("a worker's answer waits", "goal", taskStatusRunning)
	run("answer-worker")
	latest("a worker acts on its answer", first, "asked", taskStatusRunning)
	want("a worker acts on its answer", "goal", taskStatusRunning)
	completed("answer-worker")
	latest("the worker's answer was acted on", first, "follow-up", taskStatusDone)

	// The session's latest task is the one being acted on, however many answers
	// back its question was, and a retried answer is still no task of its own.
	turn(boss, bossConv, "i")
	ask("", "ao-ask-i")
	completed("i")
	reply("ao-ask-i", "answer-i", 0)
	run("answer-i")
	ask("", "ao-ask-i2")
	completed("answer-i")
	turn(boss, bossConv, "j")
	completed("j")
	reply("ao-ask-i2", "answer-i2", 0)
	latest("an earlier goal's answer waits", boss, "i", taskStatusQueued)
	run("answer-i2")
	latest("an earlier goal's answer is acted on", boss, "i", taskStatusRunning)
	settle("answer-i2", domain.TurnStateFailed)
	queue(boss, bossConv, "answer-i2-again", "retry-attempt/answer-i2-again", "answer-i2")
	run("answer-i2-again")
	latest("the answer is retried", boss, "i", taskStatusRunning)
	completed("answer-i2-again")
	latest("the retry finished", boss, "j", taskStatusDone)

	// A goal that is running is the latest, whatever answer waits behind it.
	turn(boss, bossConv, "k")
	ask("", "ao-ask-k")
	completed("k")
	turn(boss, bossConv, "l")
	reply("ao-ask-k", "answer-k", 0)
	latest("a goal runs while an earlier answer waits", boss, "l", taskStatusRunning)
	completed("l")
	latest("then the answer is next", boss, "k", taskStatusQueued)
	run("answer-k")
	completed("answer-k")

	// A question a report's turn asked has no goal of its own to stand for.
	queue(boss, bossConv, "report", reportDeliveryPrefix+"1", "")
	run("report")
	ask("", "ao-ask-report")
	completed("report")
	turn(boss, bossConv, "m")
	completed("m")
	reply("ao-ask-report", "answer-report", 0)
	run("answer-report")
	latest("a report's question answered late leaves the newest goal", boss, "m", taskStatusDone)
	completed("answer-report")

	// Two late answers at once: the one being acted on is the latest task.
	turn(boss, bossConv, "p")
	ask("", "ao-ask-p")
	completed("p")
	turn(boss, bossConv, "q")
	ask("", "ao-ask-q")
	ask("", "ao-ask-q2")
	completed("q")
	reply("ao-ask-p", "answer-p", 0)
	reply("ao-ask-q", "answer-q", 0)
	run("answer-p")
	latest("one answer runs and one waits", boss, "p", taskStatusRunning)
	want("one answer runs and one waits", "q", taskStatusQueued)
	completed("answer-p")
	latest("the other answer waits", boss, "q", taskStatusQueued)
	reply("ao-ask-q2", "answer-q2", 0)
	run("answer-q")
	want("one of its answers runs and one waits", "q", taskStatusRunning)
	completed("answer-q")
	want("the second of its answers waits", "q", taskStatusQueued)
	run("answer-q2")
	completed("answer-q2")
	want("both acted on", "q", taskStatusDone)

	// A newer goal that waits its turn is not hidden behind an earlier answer,
	// unless the answer's turn waits for the user.
	turn(boss, bossConv, "r")
	ask("", "ao-ask-r")
	completed("r")
	reply("ao-ask-r", "answer-r", 0)
	queue(boss, bossConv, "s", "", "")
	latest("a newer goal waits behind a waiting answer", boss, "s", taskStatusQueued)
	run("answer-r")
	latest("a newer goal waits behind a running answer", boss, "s", taskStatusQueued)
	want("its answer is acted on", "r", taskStatusRunning)
	must(store.UpsertActivity(ctx, bossConv.ID, "provider-answer-r", domain.ConversationActivity{
		ID: "may-i", ProviderItemID: "may-i", RequestID: "may-i", Kind: domain.ActivityKindApproval,
		Status: domain.ActivityStatusPending, Summary: "may I", Detail: []byte(`{}`),
	}, tick()))
	latest("the answer's turn asks for approval", boss, "r", taskStatusNeedsInput)
	must(store.ResolveApproval(ctx, bossConv.ID, "may-i", `{}`, start))
	completed("answer-r")
	run("s")
	latest("the newer goal runs", boss, "s", taskStatusRunning)
	completed("s")

	// A question asked in the turn that got a team answer is the goal's that
	// asked for the team.
	third, thirdConv := chat(domain.KindWorker)
	ledger = func(context.Context, []string, []string) ([]domain.StaffingCall, error) {
		return []domain.StaffingCall{{Call: domain.DecisionCall{
			ID: "team", Choice: domain.DecisionChoiceOption, Option: 1,
			StandingEntryID: "team-yes", Raised: domain.DecisionRaisedPayload{OwnerSessionID: boss.ID, OriginTurnID: "teamwork"},
		}}}, nil
	}
	turn(boss, bossConv, "teamwork")
	spawn("provider-teamwork", third)
	turn(third, thirdConv, "third-work")
	completed("third-work")
	completed("teamwork")
	queue(boss, bossConv, "team-answer", answerDeliveryPrefix+"team-yes", "")
	run("team-answer")
	ask("", "ao-ask-team")
	completed("team-answer")
	// A newer goal is done, so only the walk back through the team answer finds
	// the goal that asked.
	turn(boss, bossConv, "u")
	completed("u")
	reply("ao-ask-team", "team-late", 0)
	run("team-late")
	latest("a team answer's question is answered late", boss, "teamwork", taskStatusRunning)
	if got := local.observeTask(ctx, taskID{session: string(boss.ID), latest: true}).result; !slices.Contains(got.SessionIDs, string(third.ID)) {
		t.Errorf("after a team answer's question the CLI reads %v, want the goal's own worker", got.SessionIDs)
	}
	completed("team-late")
	latest("and acted on", boss, "u", taskStatusDone)

	// A failed or stopped answer is still its task's, though other work ran in
	// between, until a newer task or a later answer follows it.
	turn(first, firstConv, "asked-again")
	askIn(firstConv, "", "ao-ask-worker-again")
	completed("asked-again")
	turn(first, firstConv, "follow-up-again")
	completed("follow-up-again")
	replyIn(first, firstConv, "ao-ask-worker-again", "answer-worker-again", 0)
	run("answer-worker-again")
	settle("answer-worker-again", domain.TurnStateFailed)
	latest("a worker's answer failed", first, "asked-again", taskStatusFailed)
	want("a worker's answer failed", "goal", taskStatusFailed)

	turn(boss, bossConv, "v")
	ask("", "ao-ask-v")
	completed("v")
	turn(boss, bossConv, "w")
	completed("w")
	reply("ao-ask-v", "answer-v", 0)
	run("answer-v")
	settle("answer-v", domain.TurnStateInterrupted)
	latest("an earlier goal's answer is stopped", boss, "v", taskStatusFailed)
	queue(boss, bossConv, "report-v", reportDeliveryPrefix+"v", "")
	run("report-v")
	completed("report-v")
	latest("a report follows the stopped answer", boss, "v", taskStatusFailed)
	turn(boss, bossConv, "x")
	completed("x")
	latest("a newer goal follows it", boss, "x", taskStatusDone)

	turn(boss, bossConv, "y")
	ask("", "ao-ask-y")
	completed("y")
	turn(boss, bossConv, "z")
	ask("", "ao-ask-z")
	completed("z")
	reply("ao-ask-y", "answer-y", 0)
	run("answer-y")
	settle("answer-y", domain.TurnStateFailed)
	latest("an answer fails", boss, "y", taskStatusFailed)
	reply("ao-ask-z", "answer-z", 0)
	run("answer-z")
	completed("answer-z")
	latest("a later answer completes", boss, "z", taskStatusDone)
}
