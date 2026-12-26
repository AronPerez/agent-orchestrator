package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// recordReads reads for a record as the daemon does, and fails a goal reading
// started inside another one.
type recordReads struct {
	t       *testing.T
	root    http.Handler
	goals   int
	reading bool
}

func (r *recordReads) read(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1", http.NoBody)
	if err != nil {
		return domain.TaskStatus{}, err
	}
	status, err := daemonTaskStatus(req, r.root, string(session), turn, nil, nil, nil)
	var api apiResponseError
	if errors.As(err, &api) && api.ErrorBody.Code == "SESSION_NOT_FOUND" {
		return status, swarmsvc.ErrSessionGone
	}
	return status, err
}

func (r *recordReads) Goal(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error) {
	if r.reading {
		r.t.Error("a goal reading started another one")
	}
	r.goals++
	r.reading = true
	defer func() { r.reading = false }()
	return r.read(ctx, session, turn)
}

func (r *recordReads) Worker(ctx context.Context, session domain.SessionID) (domain.TaskStatus, error) {
	return r.read(domain.WithWorkerRead(ctx), session, "")
}

// deletedWorkers is one goal over the real routes and the record behind them.
type deletedWorkers struct {
	t       *testing.T
	store   *sqlite.Store
	record  *swarmsvc.Service
	records http.Handler
	reads   *recordReads
	lookups int
	now     time.Time
	boss    domain.SessionRecord
	goalIn  domain.ConversationRecord
}

func newDeletedWorkers(t *testing.T) *deletedWorkers {
	t.Helper()
	cfg := setConfigEnv(t)
	w := &deletedWorkers{t: t, store: sqlitetest.MustOpen(t), now: time.Now().UTC().Add(-time.Hour).Truncate(time.Second)}
	w.must(w.store.UpsertProject(context.Background(), domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: w.now}))
	w.reads = &recordReads{t: t}
	w.restart()
	routes := serveTaskChats(t, cfg, w.store, nil)
	w.reads.root = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/swarms" {
			w.lookups++
			w.records.ServeHTTP(rw, r)
			return
		}
		routes.ServeHTTP(rw, r)
	})
	w.boss, w.goalIn = newTaskChat(t, w.store, domain.KindOrchestrator, w.now)
	w.turn(w.boss, w.goalIn, "goal", domain.GoalMessageIDPrefix+"goal", "build it")
	return w
}

// restart replaces the record service, as a new daemon on the same database would.
func (w *deletedWorkers) restart() {
	w.record = swarmsvc.New(swarmsvc.Deps{Store: w.store, Reader: w.reads, Now: func() time.Time { return w.now }})
	w.records = httpd.NewRouterWithControl(config.Config{}, slog.New(slog.DiscardHandler), nil, httpd.APIDeps{Swarms: w.record}, httpd.ControlDeps{})
}

func (w *deletedWorkers) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *deletedWorkers) tick() time.Time {
	w.now = w.now.Add(time.Second)
	return w.now
}

func (w *deletedWorkers) turn(rec domain.SessionRecord, conv domain.ConversationRecord, id, clientID, text string) {
	w.t.Helper()
	queueTaskMessage(w.t, w.store, rec, conv, domain.ConversationMessage{
		ID: "message-" + id, ClientMessageID: clientID, Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: text,
	}, id, "", w.tick())
	w.must(w.store.MarkTurnDispatching(context.Background(), id))
	w.must(w.store.BindTurnToProvider(context.Background(), id, "provider-"+id, w.tick()))
}

func (w *deletedWorkers) settle(turn string, state domain.TurnState, message string) {
	w.t.Helper()
	w.must(w.store.SettleTurnByID(context.Background(), turn, state, message, w.tick()))
}

// worker is one the goal started, at work on its turn.
func (w *deletedWorkers) worker(turn string) domain.SessionID {
	w.t.Helper()
	rec, conv := newTaskChat(w.t, w.store, domain.KindWorker, w.tick())
	w.must(w.store.UpsertActivity(context.Background(), w.goalIn.ID, "provider-goal", domain.ConversationActivity{
		ID: "spawn-" + turn, ProviderItemID: "spawn-" + turn, Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
		Summary: "spawn", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(rec.ID) + `"}`),
	}, w.tick()))
	w.turn(rec, conv, turn, "", "do it")
	return rec.ID
}

// report is a report of the worker, claimed for delivery.
func (w *deletedWorkers) report(id domain.SessionID) reportsvc.PreparedBatch {
	w.t.Helper()
	rec := domain.ReportRecord{
		ID: "rpt", SessionID: id, ProjectID: "repo", State: domain.ReportCheckpoint, Note: "built it",
		CreatedAt: w.tick(), DeliveryState: domain.ReportPending, AvailableAt: w.now, RepeatCount: 1,
	}
	_, err := w.store.CreateReport(context.Background(), rec)
	w.must(err)
	claimed, err := w.store.ClaimPendingReportBatch(context.Background(), rec.Lane(), "token", w.tick())
	w.must(err)
	return reportsvc.PreparedBatch{ProjectID: "repo", Token: "token", Reports: claimed}
}

// sweep reads every record twice, far enough apart for a finished goal to end.
func (w *deletedWorkers) sweep() domain.Swarm {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range 2 {
		w.now = w.now.Add(2 * time.Minute)
		w.must(w.record.Sweep(ctx))
	}
	swarms, err := w.store.ListSwarms(ctx, domain.SwarmFilter{})
	w.must(err)
	if len(swarms) != 1 {
		w.t.Fatalf("records = %+v", swarms)
	}
	return swarms[0]
}

func (w *deletedWorkers) archive(id domain.SessionID) {
	w.t.Helper()
	rec, _, err := w.store.GetSession(context.Background(), id)
	w.must(err)
	rec.IsTerminated = true
	w.must(w.store.UpdateSession(context.Background(), rec))
}

func (w *deletedWorkers) remove(id domain.SessionID) {
	w.t.Helper()
	w.record.CopyBeforeDelete(context.Background(), id)
	deleted, err := w.store.DeleteTerminatedSession(context.Background(), id)
	w.must(err)
	if !deleted {
		w.t.Fatalf("%s was not deleted", id)
	}
}

func (w *deletedWorkers) status() taskResult {
	w.t.Helper()
	out, _, _ := executeCLI(w.t, fakeClockDeps(), "task", "status", string(w.boss.ID)+":goal", "--json")
	return taskJSON(w.t, out)
}

// A deleted worker counts as the record last read it, so deleting one never
// changes how its goal reads.
func TestADeletedWorkerCountsAsItsRecordKeptIt(t *testing.T) {
	archived := "session SESSION was archived before the task finished"
	for _, tc := range []struct {
		name       string
		end        func(w *deletedWorkers, id domain.SessionID)
		status     string
		reason     string
		state      domain.SwarmState
		savedState domain.SwarmWorkerState
		restart    bool
	}{
		{
			name: "finished, then a restart", restart: true,
			end:    func(w *deletedWorkers, _ domain.SessionID) { w.settle("work", domain.TurnStateCompleted, "") },
			status: taskStatusDone, reason: "the orchestrator and its 1 worker(s) finished",
			state: domain.SwarmDone, savedState: domain.SwarmWorkerFinished,
		},
		{
			name:   "failed",
			end:    func(w *deletedWorkers, _ domain.SessionID) { w.settle("work", domain.TurnStateFailed, "tests failed") },
			status: taskStatusFailed, reason: "worker SESSION failed: tests failed",
			state: domain.SwarmFailed, savedState: domain.SwarmWorkerFailed,
		},
		{
			name:   "archived at work",
			end:    func(*deletedWorkers, domain.SessionID) {},
			status: taskStatusFailed, reason: "worker SESSION failed: " + archived,
			state: domain.SwarmFailed, savedState: domain.SwarmWorkerFailed,
		},
		{
			name: "stopped at work by the archive, then a restart", restart: true,
			end: func(w *deletedWorkers, id domain.SessionID) {
				w.record.Press(context.Background(), "", id, swarmsvc.Press{RunningOnly: true})
				w.settle("work", domain.TurnStateInterrupted, "")
			},
			status: taskStatusFailed, reason: "worker SESSION failed: " + archived,
			state: domain.SwarmFailed, savedState: domain.SwarmWorkerStopped,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDeletedWorkers(t)
			id := w.worker("work")
			w.sweep()
			tc.end(w, id)
			w.archive(id)
			w.remove(id)
			w.settle("goal", domain.TurnStateCompleted, "")
			if tc.restart {
				w.restart()
			}

			reason := strings.ReplaceAll(tc.reason, "SESSION", string(id))
			if got := w.status(); got.Status != tc.status || got.Reason != reason {
				t.Errorf("status = %s (%s), want %s (%s)", got.Status, got.Reason, tc.status, reason)
			}
			got := w.sweep()
			if got.State != tc.state || got.EndedAt == nil {
				t.Errorf("record = %s, ended %v, want %s", got.State, got.EndedAt, tc.state)
			}
			if len(got.Workers) != 1 || got.Workers[0].SessionID != id || got.Workers[0].State != tc.savedState {
				t.Errorf("recorded workers = %+v", got.Workers)
			}
		})
	}
}

func TestADeletedWorkerNothingWasSavedForNeverReadsDone(t *testing.T) {
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.archive(id)
	w.remove(id)
	w.settle("goal", domain.TurnStateCompleted, "")
	for _, step := range []string{"not listed", "listed after the delete"} {
		if got := w.status(); got.Status != taskStatusRunning || !strings.Contains(got.Reason, string(id)+" (could not be read: ") {
			t.Errorf("%s: status = %s (%s)", step, got.Status, got.Reason)
		}
		if got := w.sweep(); got.State != domain.SwarmOpen {
			t.Errorf("%s: record = %s", step, got.State)
		}
	}
}

// What a worker does after its goal's record ended is not the goal's, so after a
// delete the goal reads as that record.
func TestADeletedWorkersLaterWorkIsNotItsEndedGoals(t *testing.T) {
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.settle("goal", domain.TurnStateCompleted, "")
	ended := w.sweep()
	if ended.State != domain.SwarmDone {
		t.Fatalf("record before the later work = %s", ended.State)
	}
	rec, _, err := w.store.GetSession(context.Background(), id)
	w.must(err)
	conv, err := w.store.ConversationForSession(context.Background(), id)
	w.must(err)
	w.turn(rec, conv, "later", "", "and this")
	w.settle("later", domain.TurnStateFailed, "unrelated")
	w.archive(id)
	w.remove(id)

	if got := w.status(); got.Status != taskStatusDone {
		t.Errorf("status = %s (%s), want done", got.Status, got.Reason)
	}
	if got := w.sweep(); got.State != domain.SwarmDone || !got.EndedAt.Equal(*ended.EndedAt) || got.Workers[0].State != domain.SwarmWorkerFinished {
		t.Errorf("record = %s, ended %v, workers %+v", got.State, got.EndedAt, got.Workers)
	}
}

func TestADeletedWorkerLeavesTheOthersHoldingTheGoal(t *testing.T) {
	w := newDeletedWorkers(t)
	gone, busy := w.worker("work"), w.worker("more")
	w.sweep()
	w.settle("work", domain.TurnStateCompleted, "")
	w.archive(gone)
	w.remove(gone)
	w.settle("goal", domain.TurnStateCompleted, "")
	if got := w.status(); got.Status != taskStatusRunning || !strings.HasSuffix(got.Reason, "still working: "+string(busy)+" (running)") {
		t.Errorf("status beside a busy worker = %s (%s)", got.Status, got.Reason)
	}
	if got := w.sweep(); got.State != domain.SwarmOpen {
		t.Errorf("record beside a busy worker = %s", got.State)
	}
}

// Deleting a worker deletes its reports, and the orchestrator may do that in the
// very turn that takes the last one: that turn is still the goal's.
func TestADeletedWorkersReportIsStillFollowed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		clientID func(reportsvc.PreparedBatch) string
		text     func(reportsvc.PreparedBatch) string
	}{
		{"on its own", reportsvc.PreparedBatch.IdempotencyKey, reportsvc.PreparedBatch.Render},
		{"with other events", func(reportsvc.PreparedBatch) string { return "delivery:both" }, reportsvc.PreparedBatch.Render},
		{"in a wake", reportsvc.PreparedBatch.IdempotencyKey, func(b reportsvc.PreparedBatch) string {
			return "What's new:\n\n" + b.RenderByWorker() + "\n\nStatus:\n- none"
		}},
		{"with a user's message", func(reportsvc.PreparedBatch) string { return "typed" }, func(b reportsvc.PreparedBatch) string { return b.AppendToUserMessage("and this") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w := newDeletedWorkers(t)
			id := w.worker("work")
			w.settle("work", domain.TurnStateCompleted, "")
			w.settle("goal", domain.TurnStateCompleted, "")
			batch := w.report(id)
			w.turn(w.boss, w.goalIn, "answer", tc.clientID(batch), tc.text(batch))
			_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.tick(), "answer")
			w.must(err)

			answering := func(step string) {
				t.Helper()
				if got := w.status(); got.Status != taskStatusRunning || got.Reason != "the orchestrator is answering its workers' reports" {
					t.Errorf("%s: status = %s (%s)", step, got.Status, got.Reason)
				}
				if got := w.sweep(); got.State != domain.SwarmOpen {
					t.Errorf("%s: record = %s", step, got.State)
				}
			}
			answering("before the delete")
			w.archive(id)
			w.remove(id)
			answering("after the delete")

			w.must(w.store.SettleAssistantMessage(ctx, w.goalIn.ID, "reply", "provider-answer", "all merged", "reply", w.tick()))
			w.settle("answer", domain.TurnStateCompleted, "")
			if got := w.status(); got.Status != taskStatusDone {
				t.Errorf("once answered: status = %s (%s)", got.Status, got.Reason)
			}
			if got := w.sweep(); got.State != domain.SwarmDone || got.Result != "all merged" {
				t.Errorf("once answered: record = %s with result %q", got.State, got.Result)
			}
		})
	}
}

// A restart closes a report still waiting in the orchestrator's queue as never
// delivered. Once its worker is deleted it cannot come again, so its closed turn
// must not fail the goal.
func TestADeletedWorkersUndeliveredReportDoesNotFailItsGoal(t *testing.T) {
	ctx := context.Background()
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.sweep()
	w.settle("work", domain.TurnStateCompleted, "")
	w.settle("goal", domain.TurnStateCompleted, "")
	batch := w.report(id)
	queueTaskMessage(t, w.store, w.boss, w.goalIn, domain.ConversationMessage{
		ID: "message-answer", ClientMessageID: batch.IdempotencyKey(), Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: batch.Render(),
	}, "answer", "", w.tick())
	_, err := w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.tick(), "answer")
	w.must(err)
	w.must(w.store.SettleOrphanedTurns(ctx, w.boss.ID, "", w.tick()))
	turn, err := w.store.TurnByID(ctx, "answer")
	w.must(err)
	if turn.State != domain.TurnStateFailed || turn.ErrorMessage != domain.TurnErrorNeverDelivered {
		t.Fatalf("waiting turn = %s %q", turn.State, turn.ErrorMessage)
	}
	if got := w.status(); got.Status != taskStatusRunning || !strings.HasSuffix(got.Reason, "has not reached the orchestrator yet") {
		t.Errorf("before the delete: status = %s (%s)", got.Status, got.Reason)
	}
	w.archive(id)
	w.remove(id)

	if got := w.status(); got.Status != taskStatusDone {
		t.Errorf("after the delete: status = %s (%s), want done", got.Status, got.Reason)
	}
	if got := w.sweep(); got.State != domain.SwarmDone {
		t.Errorf("after the delete: record = %s (%s), want done", got.State, got.Reason)
	}
}

// A wake lists every live worker with its link, whoever reported: a turn that
// only names a worker is not one that took its report.
func TestAWakeThatOnlyNamesADeletedWorkerIsNotItsGoals(t *testing.T) {
	w := newDeletedWorkers(t)
	id := w.worker("work")
	w.settle("work", domain.TurnStateCompleted, "")
	w.settle("goal", domain.TurnStateCompleted, "")
	w.sweep()
	link := "[builder](ao://sessions/repo/" + string(id) + ")"
	other := reportsvc.PreparedBatch{ID: "report-batch:other", Reports: []domain.ReportRecord{{
		ID: "rpt", SessionID: "repo-99", ProjectID: "repo", State: domain.ReportDone, Note: "took over from " + link + ":\n" + link,
	}}}
	w.turn(w.boss, w.goalIn, "wake", other.ID, "What's new:\n\n"+other.RenderByWorker()+"\n\nStatus:\n- "+link+": working")
	w.settle("wake", domain.TurnStateFailed, "unrelated")
	w.archive(id)
	w.remove(id)
	if got := w.status(); got.Status != taskStatusDone {
		t.Errorf("status = %s (%s), want done", got.Status, got.Reason)
	}
}

func TestAReportIsKnownByItsHeading(t *testing.T) {
	report := func(id string, change func(*domain.ReportRecord)) reportsvc.PreparedBatch {
		rec := domain.ReportRecord{ID: "rpt", SessionID: domain.SessionID(id), ProjectID: "repo", State: domain.ReportNeedsInput, Note: "which color?"}
		change(&rec)
		return reportsvc.PreparedBatch{Reports: []domain.ReportRecord{rec}}
	}
	for name, change := range map[string]func(*domain.ReportRecord){
		"plain":     func(*domain.ReportRecord) {},
		"named":     func(r *domain.ReportRecord) { r.SessionDisplayName = "[odd] name" },
		"repeated":  func(r *domain.ReportRecord) { r.RepeatCount = 3 },
		"routine":   func(r *domain.ReportRecord) { r.SessionHidden, r.SessionDisplayName = true, "nightly" },
		"stateless": func(r *domain.ReportRecord) { r.State, r.Note, r.Message = "", "", "hello" },
	} {
		for form, render := range map[string]func(reportsvc.PreparedBatch) string{"alone": reportsvc.PreparedBatch.Render, "by worker": reportsvc.PreparedBatch.RenderByWorker} {
			msg := taskMessage{Role: "user", ClientMessageID: "report-batch:x", Text: render(report("repo-2", change))}
			if !msg.carriesReportOf("repo-2") || msg.carriesReportOf("2") || msg.carriesReportOf("repo-22") {
				t.Errorf("%s report, %s: not known as repo-2's:\n%s", name, form, msg.Text)
			}
		}
	}
}

// The record reads its goal through the routes, and a goal with a deleted worker
// reads the record back: neither the sweep nor the copy taken before a delete may
// wait for itself or start another reading.
func TestARecordReadInsideItsOwnReadingReturns(t *testing.T) {
	w := newDeletedWorkers(t)
	first, second := w.worker("work"), w.worker("more")
	w.sweep()
	for _, id := range []domain.SessionID{first, second} {
		w.settle(map[domain.SessionID]string{first: "work", second: "more"}[id], domain.TurnStateCompleted, "")
		w.archive(id)
	}
	w.remove(first)
	w.settle("goal", domain.TurnStateCompleted, "")

	inside := func(step string, act func()) {
		t.Helper()
		w.lookups, w.reads.goals = 0, 0
		act()
		if w.lookups == 0 || w.reads.goals == 0 || w.reads.goals > 2 {
			t.Errorf("%s: %d goal readings, %d lookups", step, w.reads.goals, w.lookups)
		}
	}
	// The copy holds the record's write turn while it reads the goal, and saves
	// nothing if that takes longer than its limit.
	inside("the copy before a delete", func() { w.remove(second) })
	var got domain.Swarm
	inside("two sweeps", func() { got = w.sweep() })
	if got.State != domain.SwarmDone || slices.ContainsFunc(got.Workers, func(worker domain.SwarmWorker) bool { return worker.State != domain.SwarmWorkerFinished }) {
		t.Errorf("record = %s %+v", got.State, got.Workers)
	}
}
