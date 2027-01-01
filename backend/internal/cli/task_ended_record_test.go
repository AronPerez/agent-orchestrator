package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// endedGoal is a goal whose worker finished, and whose record ended as done.
func endedGoal(t *testing.T) (w *deletedWorkers, worker domain.SessionRecord, conv domain.ConversationRecord) {
	t.Helper()
	w = newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.say("goal", "shipped it")
	w.settle("goal", domain.TurnStateCompleted, "")
	if got := w.sweep(); got.State != domain.SwarmDone {
		t.Fatalf("record = %s, want done", got.State)
	}
	worker, _, err := w.store.GetSession(context.Background(), id)
	w.must(err)
	conv, err = w.store.ConversationForSession(context.Background(), id)
	w.must(err)
	return w, worker, conv
}

// more gives a worker another turn, which it is at work on.
func (w *deletedWorkers) more(id domain.SessionID) {
	w.t.Helper()
	rec, _, err := w.store.GetSession(context.Background(), id)
	w.must(err)
	conv, err := w.store.ConversationForSession(context.Background(), id)
	w.must(err)
	w.turn(rec, conv, "more", "", "one more thing")
}

func (w *deletedWorkers) say(turn, text string) {
	w.t.Helper()
	w.must(w.store.SettleAssistantMessage(context.Background(), w.goalIn.ID, "reply-"+turn, "provider-"+turn, text, "reply-"+turn, w.tick()))
}

// atWork is an agent at work with no turn, as one its own background job woke is.
func (w *deletedWorkers) atWork(id domain.SessionID, working bool) {
	w.t.Helper()
	rec, _, err := w.store.GetSession(context.Background(), id)
	w.must(err)
	rec.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().UTC()}
	if working {
		rec.Activity.State = domain.ActivityActive
	}
	w.must(w.store.UpdateSession(context.Background(), rec))
}

func (w *deletedWorkers) wantStatus(step, status string) {
	w.t.Helper()
	if got := w.status(); got.Status != status {
		w.t.Errorf("%s: status = %s (%s), want %s", step, got.Status, got.Reason, status)
	}
}

// What a worker is given after its goal's record ended as done is not the goal's,
// however it shows: as a turn, a question, background work, or a report to the
// same orchestrator.
func TestAWorkersLaterWorkLeavesItsFinishedGoalDone(t *testing.T) {
	ctx := context.Background()
	w, worker, conv := endedGoal(t)
	want := func(step string) {
		t.Helper()
		w.wantStatus(step, taskStatusDone)
		// The record reads the goal too, and keeps the answer the goal ended with.
		if got := w.sweep(); got.State != domain.SwarmDone || got.Result != "shipped it" || len(got.Workers) != 1 || got.Workers[0].State != domain.SwarmWorkerFinished {
			t.Errorf("%s: record = %s with result %q, workers %+v", step, got.State, got.Result, got.Workers)
		}
	}
	want("nothing followed")
	reason := w.status().Reason

	w.atWork(worker.ID, true)
	want("a background job woke the worker")
	w.atWork(worker.ID, false)
	w.turn(worker, conv, "later", "", "and this")
	want("the worker is on later work")
	w.must(w.store.UpsertActivity(ctx, conv.ID, "", domain.ConversationActivity{
		ID: "ask", ProviderItemID: "ask", RequestID: "ask", Kind: domain.ActivityKindUserInput,
		Status: domain.ActivityStatusPending, Summary: "Which one?", Detail: []byte(`{}`),
	}, w.tick()))
	want("the later work asks")
	w.settle("later", domain.TurnStateFailed, "unrelated")
	want("the later work failed with its question open")

	batch := w.report(worker.ID)
	want("the later work's report waits")
	w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
	_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.tick(), "answer")
	w.must(err)
	want("the orchestrator answers that report")
	w.say("answer", "noted")
	w.settle("answer", domain.TurnStateFailed, "unrelated")
	want("that answer failed")

	if got := w.status().Reason; got != reason {
		t.Errorf("reason = %q, want it unchanged: %q", got, reason)
	}
}

// A goal whose own turn goes on after its record ended is at work again, with
// everything it has.
func TestAGoalThatGoesOnAfterItsRecordEndedIsReadAsItIs(t *testing.T) {
	ctx := context.Background()
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.must(w.store.UpsertActivity(ctx, w.goalIn.ID, "", domain.ConversationActivity{
		ID: "ask", ProviderItemID: "ask", RequestID: "ask", Kind: domain.ActivityKindUserInput,
		Status: domain.ActivityStatusPending, Summary: "Which one?", Detail: []byte(`{}`),
	}, w.tick()))
	w.settle("goal", domain.TurnStateCompleted, "")
	w.must(w.store.ResolveApproval(ctx, w.goalIn.ID, "ask", `{"action":"accept"}`, w.tick()))
	if got := w.sweep(); got.State != domain.SwarmDone {
		t.Fatalf("record = %s, want done", got.State)
	}
	w.wantStatus("the record ended", taskStatusDone)

	msg := (&ports.ChatInputAnswerMessage{Text: "that one"}).UserMessage("ask")
	w.turn(w.boss, w.goalIn, "late", msg.ClientMessageID, "that one")
	w.wantStatus("the goal acts on a late answer", taskStatusRunning)
	w.more(id)
	w.settle("late", domain.TurnStateCompleted, "")
	w.wantStatus("its worker is at work again", taskStatusRunning)
	w.settle("more", domain.TurnStateFailed, "tests failed")
	w.wantStatus("its worker failed", taskStatusFailed)
}

// A worker that the orchestrator starts or queues when it wakes by itself is the
// goal's, also after the goal's record ended. It is filed under the last turn,
// which can be one that answered a report.
func TestAWorkerStartedOnAWakeAfterTheRecordEndedIsRead(t *testing.T) {
	ctx := context.Background()
	for _, last := range []string{"goal", "answer"} {
		ended := func(t *testing.T) *deletedWorkers {
			t.Helper()
			w := newDeletedWorkers(t)
			id := w.worker("work")
			w.settle("work", domain.TurnStateCompleted, "")
			w.settle("goal", domain.TurnStateCompleted, "")
			if last == "answer" {
				batch := w.report(id)
				w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
				_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.tick(), "answer")
				w.must(err)
				w.settle("answer", domain.TurnStateCompleted, "")
			}
			if got := w.sweep(); got.State != domain.SwarmDone {
				t.Fatalf("record = %s, want done", got.State)
			}
			w.wantStatus("the record ended", taskStatusDone)
			return w
		}
		t.Run("started after "+last, func(t *testing.T) {
			w := ended(t)
			rec, conv := newTaskChat(t, w.store, domain.KindWorker, w.tick())
			w.must(w.store.UpsertActivity(ctx, w.goalIn.ID, "", domain.ConversationActivity{
				ID: "spawn-woken", ProviderItemID: "spawn-woken", Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
				Summary: "spawn", Detail: []byte(`{"action":"session.spawned","originTurnId":"` + last + `","targetSessionId":"` + string(rec.ID) + `"}`),
			}, w.tick()))
			w.turn(rec, conv, "woken-work", "", "one more part")
			w.wantStatus("the new worker is at work", taskStatusRunning)
			w.settle("woken-work", domain.TurnStateFailed, "tests failed")
			w.wantStatus("the new worker failed", taskStatusFailed)
		})
		t.Run("queued after "+last, func(t *testing.T) {
			w := ended(t)
			_, err := w.store.EnqueueBacklogTask(ctx, domain.BacklogTask{
				ID: "queued", ProjectID: "repo", Name: "more", Prompt: "more", CreatedBy: string(w.boss.ID), CreatedAt: w.tick(), OriginTurnID: last,
			})
			w.must(err)
			w.wantStatus("the new worker waits in the queue", taskStatusRunning)
		})
	}
}

func TestAWorkerStartedOnAWakeAfterALaterReportLeavesTheGoalDone(t *testing.T) {
	ctx := context.Background()
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.settle("goal", domain.TurnStateCompleted, "")
	batch := w.report(id)
	w.turn(w.boss, w.goalIn, "first", batch.IdempotencyKey(), batch.Render())
	_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.now, "first")
	w.must(err)
	w.must(w.store.SettleTurnByID(ctx, "first", domain.TurnStateCompleted, "", w.now.Add(250*time.Millisecond)))
	ended := w.sweep()
	if ended.State != domain.SwarmDone {
		t.Fatalf("record = %s, want done", ended.State)
	}

	w.more(id)
	w.settle("more", domain.TurnStateCompleted, "")
	report := domain.ReportRecord{
		ID: "later", SessionID: id, ProjectID: "repo", State: domain.ReportCheckpoint, Note: "other work",
		CreatedAt: w.tick(), DeliveryState: domain.ReportPending, AvailableAt: w.now, RepeatCount: 1,
	}
	_, err = w.store.CreateReport(ctx, report)
	w.must(err)
	batch.Reports, err = w.store.ClaimPendingReportBatch(ctx, report.Lane(), "later-token", w.tick())
	w.must(err)
	batch.Token = "later-token"
	w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
	_, err = w.store.AcknowledgeReportBatch(ctx, "repo", batch.Token, w.tick(), "answer")
	w.must(err)
	w.settle("answer", domain.TurnStateCompleted, "")
	w.wantStatus("the later report was answered", taskStatusDone)

	rec, conv := newTaskChat(t, w.store, domain.KindWorker, w.tick())
	w.must(w.store.UpsertActivity(ctx, w.goalIn.ID, "", domain.ConversationActivity{
		ID: "spawn-woken", ProviderItemID: "spawn-woken", Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
		Summary: "spawn", Detail: []byte(`{"action":"session.spawned","originTurnId":"answer","targetSessionId":"` + string(rec.ID) + `"}`),
	}, w.tick()))
	w.turn(rec, conv, "woken-work", "", "another part")
	w.wantStatus("the wake belongs to the later report", taskStatusDone)
	read, err := w.reads.read(ctx, w.boss.ID, "goal")
	w.must(err)
	if read.Status != taskStatusDone || slices.Contains(read.SessionIDs, string(rec.ID)) || slices.Contains(read.Turns, "answer") {
		t.Errorf("goal followed later work: %+v", read)
	}
	if got := w.sweep(); got.State != domain.SwarmDone || len(got.Workers) != 1 || got.Workers[0].SessionID != id {
		t.Errorf("record = %s, workers %+v", got.State, got.Workers)
	}
}

func TestTaskCompletionWithinTheEndingSecond(t *testing.T) {
	ctx := context.Background()
	for _, extra := range []time.Duration{0, 250 * time.Microsecond} {
		t.Run(extra.String(), func(t *testing.T) {
			w := newDeletedWorkers(t)
			id := w.worker("work")
			w.settle("goal", domain.TurnStateCompleted, "")
			beforeReport := w.now.Add(250 * time.Millisecond)
			end := beforeReport.Add(4*time.Second + 250*time.Millisecond)
			w.must(w.store.SettleTurnByID(ctx, "work", domain.TurnStateCompleted, "", end))
			if saved := w.sweep(); saved.EndedAt == nil || !saved.EndedAt.Equal(end) {
				t.Fatalf("saved end = %v, want %v", saved.EndedAt, end)
			}

			w.now = beforeReport
			batch := w.report(id)
			w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
			_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.now, "answer")
			w.must(err)
			finish := end.Add(extra)
			w.must(w.store.SettleTurnByID(ctx, "answer", domain.TurnStateCompleted, "", finish))
			w.more(id)
			want := taskStatusDone
			if extra > 0 {
				want = taskStatusRunning
			}
			w.wantStatus("worker after the answer", want)

			path := "/api/v1/sessions/" + string(w.boss.ID)
			read := func(ctx context.Context, suffix string) string {
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, path+suffix, nil)
				response := httptest.NewRecorder()
				w.reads.root.ServeHTTP(response, req)
				if response.Code != http.StatusOK || strings.Contains(response.Body.String(), finish.Format(time.RFC3339Nano)) {
					t.Errorf("%s returned %d %s", suffix, response.Code, response.Body)
				}
				return response.Body.String()
			}
			read(ctx, "/task?turn=goal")
			internal, completed := domain.WithTaskCompletions(ctx)
			if read(ctx, "/conversation") != read(internal, "/conversation") || completed["answer"] == nil || !completed["answer"].Equal(finish) {
				t.Error("internal read must capture the exact finish without changing the page")
			}
		})
	}
}

// What the orchestrator asks when it wakes by itself is filed under the last turn,
// so it is the goal's until another message has come in.
func TestAQuestionAskedOnAWakeAfterTheRecordEndedNeedsInput(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []domain.ActivityKind{domain.ActivityKindUserInput, domain.ActivityKindApproval} {
		t.Run(string(kind), func(t *testing.T) {
			w, _, _ := endedGoal(t)
			ask := func(id string) {
				t.Helper()
				w.must(w.store.UpsertActivity(ctx, w.goalIn.ID, "", domain.ConversationActivity{
					ID: id, ProviderItemID: id, RequestID: id, Kind: kind,
					Status: domain.ActivityStatusPending, Summary: "May I?", Detail: []byte(`{}`),
				}, w.tick()))
			}
			ask("woken")
			w.wantStatus("the orchestrator asks", taskStatusNeedsInput)
			w.must(w.store.ResolveApproval(ctx, w.goalIn.ID, "woken", `{"action":"accept"}`, w.tick()))
			w.wantStatus("it has its answer", taskStatusDone)

			w.turn(w.boss, w.goalIn, "other", "typed", "something else")
			w.settle("other", domain.TurnStateCompleted, "")
			ask("other-woken")
			w.wantStatus("it asks about a later message", taskStatusDone)
		})
	}
}

// A report the worker made by the time the record ended is the goal's, even in
// that same second: the goal goes on until the orchestrator has dealt with it.
func TestAReportMadeBeforeTheRecordEndedKeepsItsGoalLive(t *testing.T) {
	w, worker, conv := endedGoal(t)
	swarms, err := w.store.ListSwarms(context.Background(), domain.SwarmFilter{})
	w.must(err)
	w.now = swarms[0].EndedAt.Add(-time.Second + 300*time.Millisecond)
	batch := w.report(worker.ID)
	w.now = w.now.Add(time.Minute)
	w.wantStatus("the report waits", taskStatusRunning)

	w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
	_, err = w.store.AcknowledgeReportBatch(context.Background(), "repo", "token", w.tick(), "answer")
	w.must(err)
	w.wantStatus("the orchestrator answers it", taskStatusRunning)
	w.turn(worker, conv, "more", "", "one more thing")
	w.settle("answer", domain.TurnStateCompleted, "")
	w.wantStatus("the worker does what that answer asked", taskStatusRunning)
	w.settle("more", domain.TurnStateCompleted, "")
	w.wantStatus("everything finished", taskStatusDone)
}

// A deleted worker's report is known only from the chat, by the turn that took it.
// It counts, or not, as it did before the delete.
func TestDeletingAWorkerKeepsTheLastReplyOfItsFinishedGoal(t *testing.T) {
	answered := func(w *deletedWorkers, worker domain.SessionID, reply string, took time.Duration) {
		w.t.Helper()
		batch := w.report(worker)
		w.now = w.now.Truncate(time.Second).Add(-900 * time.Millisecond)
		w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
		_, err := w.store.AcknowledgeReportBatch(context.Background(), "repo", "token", w.now, "answer")
		w.must(err)
		w.now = w.now.Add(took - 2*time.Second)
		w.say("answer", reply)
		w.settle("answer", domain.TurnStateCompleted, "")
	}
	keeps := func(w *deletedWorkers, worker domain.SessionID, want string) {
		w.t.Helper()
		for _, step := range []string{"with its worker", "without it"} {
			out, _, err := executeCLI(w.t, fakeClockDeps(), "task", "wait", string(w.boss.ID)+":goal", "--until", "done", "--json")
			if err != nil || !strings.Contains(out, want) {
				w.t.Errorf("%s: %q, %v, want the reply %q", step, out, err, want)
			}
			if step == "with its worker" {
				w.archive(worker)
				w.remove(worker)
			}
		}
	}
	t.Run("the answer to its report ended the goal within a second", func(t *testing.T) {
		w := newDeletedWorkers(t)
		id := w.worker("work")
		w.settle("work", domain.TurnStateCompleted, "")
		w.say("goal", "started")
		w.settle("goal", domain.TurnStateCompleted, "")
		answered(w, id, "shipped it", 700*time.Millisecond)
		turns, err := w.store.SwarmTurns(context.Background(), []string{"answer"})
		w.must(err)
		got, answer := w.sweep(), turns["answer"]
		if got.State != domain.SwarmDone || !got.EndedAt.Equal(*answer.CompletedAt) || !answer.StartedAt.Truncate(time.Second).Equal(got.EndedAt.Truncate(time.Second)) {
			t.Fatalf("record = %s at %v, the answer ran %v to %v", got.State, got.EndedAt, answer.StartedAt, answer.CompletedAt)
		}
		keeps(w, id, "shipped it")
	})
	t.Run("a report of later work", func(t *testing.T) {
		w, worker, conv := endedGoal(t)
		w.turn(worker, conv, "later", "", "and this")
		w.settle("later", domain.TurnStateCompleted, "")
		answered(w, worker.ID, "noted", 5*time.Second)
		keeps(w, worker.ID, "shipped it")
	})
}

// Only a record known to have ended as done ends its goal.
func TestAGoalIsReadLiveWithoutARecordThatEndedAsDone(t *testing.T) {
	t.Run("the record cannot be read", func(t *testing.T) {
		w, worker, conv := endedGoal(t)
		w.turn(worker, conv, "later", "", "and this")
		read := func() string {
			t.Helper()
			got, err := w.reads.read(context.Background(), w.boss.ID, "goal")
			w.must(err)
			return got.Status
		}
		if got := read(); got != taskStatusDone {
			t.Fatalf("with its record: status = %s, want done", got)
		}
		routes := w.reads.root
		w.reads.root = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/swarms" {
				http.Error(rw, "{}", http.StatusInternalServerError)
				return
			}
			routes.ServeHTTP(rw, r)
		})
		if got := read(); got != taskStatusRunning {
			t.Errorf("without its record: status = %s, want running", got)
		}
	})
	t.Run("the record is open", func(t *testing.T) {
		w := newDeletedWorkers(t)
		id := w.worker("work")
		w.settle("work", domain.TurnStateCompleted, "")
		w.settle("goal", domain.TurnStateCompleted, "")
		w.wantStatus("everything finished", taskStatusDone)
		w.more(id)
		w.wantStatus("the worker is given more", taskStatusRunning)
	})
	t.Run("the record ended as failed", func(t *testing.T) {
		w := newDeletedWorkers(t)
		id := w.worker("work")
		w.settle("work", domain.TurnStateFailed, "tests failed")
		w.settle("goal", domain.TurnStateCompleted, "")
		if got := w.sweep(); got.State != domain.SwarmFailed {
			t.Fatalf("record = %s, want failed", got.State)
		}
		w.wantStatus("the worker failed", taskStatusFailed)
		w.more(id)
		w.wantStatus("the worker tries again", taskStatusRunning)
		w.settle("more", domain.TurnStateCompleted, "")
		w.wantStatus("the worker finished", taskStatusDone)
	})
}

// Only the goal's own record ends it: a worker is listed by the goal that started
// it, which need not be the one that is read.
func TestAnotherGoalsEndedRecordDoesNotEndThisOne(t *testing.T) {
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("goal", domain.TurnStateCompleted, "")
	w.turn(w.boss, w.goalIn, "other", "typed", "use the same worker")
	w.must(w.store.UpsertActivity(context.Background(), w.goalIn.ID, "provider-other", domain.ConversationActivity{
		ID: "spawn-again", ProviderItemID: "spawn-again", Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
		Summary: "spawn", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(id) + `"}`),
	}, w.tick()))
	// The first goal ends here, with the other one's turn already running.
	w.settle("work", domain.TurnStateCompleted, "")
	if got := w.sweep(); got.State != domain.SwarmDone {
		t.Fatalf("record = %s, want done", got.State)
	}
	w.more(id)
	w.settle("other", domain.TurnStateCompleted, "")
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(w.boss.ID)+":other", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusRunning || !slices.Contains(got.SessionIDs, string(id)) {
		t.Errorf("the other goal = %s (%s) with %v, want running", got.Status, got.Reason, got.SessionIDs)
	}
	w.wantStatus("the ended goal", taskStatusDone)
}
