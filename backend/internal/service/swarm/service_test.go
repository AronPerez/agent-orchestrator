package swarm_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/notify"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type reader struct {
	goals, workers map[domain.SessionID]domain.TaskStatus
	gone           map[domain.SessionID]bool
	reads          int
	// fail is the error reading a goal's session gives; during runs once, after
	// the next goal reading is taken and before it is returned.
	fail   map[domain.SessionID]error
	during func()
	// deadline is when the last worker read had to be answered, and caller who
	// it was asked for.
	deadline time.Time
	caller   any
	// hold runs once, inside the next worker read.
	hold func()
}

type callerKey struct{}

func (r *reader) Goal(ctx context.Context, id domain.SessionID, _ string) (domain.TaskStatus, error) {
	r.reads++
	r.caller = ctx.Value(callerKey{})
	if r.gone[id] {
		return domain.TaskStatus{}, swarm.ErrSessionGone
	}
	status, err := r.goals[id], r.fail[id]
	if during := r.during; during != nil {
		r.during = nil
		during()
	}
	return status, err
}

func (r *reader) Worker(ctx context.Context, id domain.SessionID) (domain.TaskStatus, error) {
	r.deadline, _ = ctx.Deadline()
	r.caller = ctx.Value(callerKey{})
	if hold := r.hold; hold != nil {
		r.hold = nil
		hold()
	}
	if r.gone[id] {
		return domain.TaskStatus{}, swarm.ErrSessionGone
	}
	return r.workers[id], r.fail[id]
}

type facts struct {
	*sqlite.Store
	prs   map[domain.SessionID][]domain.PullRequest
	usage map[domain.SessionID][]domain.UsageModelAggregate
	// timed is usage with its own time, which counts beside what usage holds.
	timed map[domain.SessionID][]timedUsage
	// tasks are the queued starts of each goal turn.
	tasks     map[string][]domain.BacklogTask
	terminal  map[domain.SessionID]bool
	subagents map[domain.SessionID]int64
	deleted   map[domain.SessionID]bool
}

func (f facts) ListBacklogTasks(_ context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	var out []domain.BacklogTask
	for _, turn := range filter.OriginTurnIDs {
		out = append(out, f.tasks[turn]...)
	}
	return out, nil
}

func (f facts) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	if f.deleted[id] {
		return domain.SessionRecord{}, false, nil
	}
	rec, found, err := f.Store.GetSession(ctx, id)
	if f.terminal[id] {
		rec.Mode = domain.SessionModeTUI
	}
	return rec, found, err
}

func (f facts) SwarmSubagentCount(_ context.Context, id domain.SessionID, _ time.Time) (int64, error) {
	return f.subagents[id], nil
}

func (f facts) ListPRsBySession(_ context.Context, id domain.SessionID) ([]domain.PullRequest, error) {
	return f.prs[id], nil
}

func (f facts) ListUsageModelAggregates(_ context.Context, id domain.SessionID) ([]domain.UsageModelAggregate, error) {
	rows := slices.Clone(f.usage[id])
	for _, used := range f.timed[id] {
		rows = append(rows, used.UsageModelAggregate)
	}
	return rows, nil
}

type world struct {
	t      *testing.T
	ctx    context.Context
	store  facts
	reader *reader
	svc    *swarm.Service
	clock  time.Time
	convs  map[domain.SessionID]string
	// attaching are the chats a new daemon has not attached to again.
	attaching map[domain.SessionID]bool
	// beforeNotices makes the service one from before an ending raised a notice.
	beforeNotices bool
	// lost are the requests no chat can take an answer to any more.
	lost map[string]bool
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, ctx: context.Background(), clock: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), convs: map[domain.SessionID]string{}, attaching: map[domain.SessionID]bool{}, lost: map[string]bool{}}
	w.store = facts{Store: sqlitetest.MustOpen(t), prs: map[domain.SessionID][]domain.PullRequest{}, usage: map[domain.SessionID][]domain.UsageModelAggregate{}, timed: map[domain.SessionID][]timedUsage{},
		tasks: map[string][]domain.BacklogTask{}, terminal: map[domain.SessionID]bool{}, subagents: map[domain.SessionID]int64{}, deleted: map[domain.SessionID]bool{}}
	w.reader = &reader{goals: map[domain.SessionID]domain.TaskStatus{}, workers: map[domain.SessionID]domain.TaskStatus{}, gone: map[domain.SessionID]bool{}, fail: map[domain.SessionID]error{}}
	w.restart()
	for _, id := range []string{"shop", "other"} {
		w.must(w.store.UpsertProject(w.ctx, domain.ProjectRecord{ID: id, Path: t.TempDir(), RegisteredAt: w.clock}))
	}
	return w
}

// restart replaces the service, as a new daemon on the same database would.
func (w *world) restart() {
	deps := swarm.Deps{Store: w.store, Reader: w.reader, Now: func() time.Time { return w.clock }, Log: slog.New(slog.DiscardHandler),
		Attaching: func(rec domain.SessionRecord) bool { return w.attaching[rec.ID] },
		CanAnswer: func(_ domain.SessionID, requestID string) bool { return !w.lost[requestID] }}
	if !w.beforeNotices {
		deps.Notify = notify.New(notify.Deps{Store: w.store.Store}).Notify
	}
	w.svc = swarm.New(deps)
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) tick() time.Time {
	w.clock = w.clock.Add(time.Second)
	return w.clock
}

func (w *world) session(project string, kind domain.SessionKind, name string) domain.SessionID {
	w.t.Helper()
	return w.spawn(project, kind, name, "")
}

// spawn is a session that parent started.
func (w *world) spawn(project string, kind domain.SessionKind, name string, parent domain.SessionID) domain.SessionID {
	w.t.Helper()
	at := w.tick()
	rec, err := w.store.CreateSession(w.ctx, domain.SessionRecord{
		ProjectID: domain.ProjectID(project), Kind: kind, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		DisplayName: name, ParentSessionID: parent, ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
	})
	w.must(err)
	conv, err := w.store.CreateConversation(w.ctx, "conv-"+string(rec.ID), domain.ConversationScopeSession, domain.ProjectID(project), rec.ID, at)
	w.must(err)
	w.convs[rec.ID] = conv.ID
	return rec.ID
}

func (w *world) message(to domain.SessionID, turn string, msg domain.ConversationMessage) (bool, error) {
	at := w.tick()
	msg.ID, msg.Role = "message-"+turn, domain.MessageRoleUser
	if msg.Origin == "" {
		msg.Origin = domain.MessageOriginHuman
	}
	if msg.Text == "" {
		msg.Text = "do " + turn
	}
	return w.store.AppendUserMessage(w.ctx, w.convs[to], to, "generation", msg, turn, at)
}

func (w *world) goal(to domain.SessionID, turn string, msg domain.ConversationMessage) {
	w.t.Helper()
	msg.ClientMessageID = domain.GoalMessageIDPrefix + turn
	created, err := w.message(to, turn, msg)
	w.must(err)
	if !created {
		w.t.Fatalf("goal %s was not written", turn)
	}
}

func (w *world) run(turn string) {
	w.t.Helper()
	w.must(w.store.MarkTurnDispatching(w.ctx, turn))
	w.must(w.store.BindTurnToProvider(w.ctx, turn, "provider-"+turn, w.tick()))
}

func (w *world) settle(turn string, state domain.TurnState) time.Time {
	w.t.Helper()
	at := w.tick()
	w.must(w.store.SettleTurnByID(w.ctx, turn, state, "", at))
	return at
}

func (w *world) answer(turn, text string) {
	w.t.Helper()
	for session, conv := range w.convs {
		if turns, err := w.store.SwarmTurns(w.ctx, []string{turn}); err == nil && turns[turn].SessionID == session {
			w.must(w.store.SettleAssistantMessage(w.ctx, conv, "reply-"+turn, "provider-"+turn, text, "reply-"+turn, w.tick()))
		}
	}
}

func (w *world) sweep() {
	w.t.Helper()
	w.must(w.svc.Sweep(w.ctx))
}

func (w *world) swarms(filter domain.SwarmFilter) []domain.Swarm {
	w.t.Helper()
	got, err := w.svc.List(w.ctx, "", filter, "")
	w.must(err)
	return got.Swarms
}

func (w *world) only() domain.Swarm {
	w.t.Helper()
	got := w.swarms(domain.SwarmFilter{})
	if len(got) != 1 {
		w.t.Fatalf("swarms = %+v, want one", got)
	}
	return got[0]
}

func status(state, turn string, sessions ...domain.SessionID) domain.TaskStatus {
	ids := make([]string, len(sessions))
	for i, id := range sessions {
		ids[i] = string(id)
	}
	return domain.TaskStatus{Status: state, TurnID: turn, SessionIDs: ids, Turns: []string{turn}}
}

func TestAGoalIsRecordedWithItsMessage(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	chat := w.session("shop", domain.KindWorker, "checkout chat")
	manager := w.session("shop", domain.KindWorker, "release manager")
	foreign := w.session("other", domain.KindWorker, "elsewhere")

	w.goal(boss, "by-person", domain.ConversationMessage{StartedInSessionID: chat})
	w.goal(boss, "by-session", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(manager), SenderDisplayName: "release manager", StartedInSessionID: chat, StartedFrom: domain.SwarmFromCommand})
	w.goal(boss, "by-token", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, StartedInSessionID: chat, StartedFrom: domain.SwarmFromCommand})
	asSent := "Ship the checkout.\n\nWorkers:\n- builder (codex)\n- reviewer (claude-code)\n\nFiles:\n- docs/plan.md\n" + strings.Repeat("x", 20000)
	w.goal(boss, "by-command", domain.ConversationMessage{Text: asSent, StartedFrom: domain.SwarmFromCommand})
	w.goal(boss, "foreign-chat", domain.ConversationMessage{StartedInSessionID: foreign, StartedFrom: "someday"})
	_, err := w.message(boss, "plain-send", domain.ConversationMessage{ClientMessageID: "composer-1"})
	w.must(err)
	_, err = w.message(boss, "opening", domain.ConversationMessage{ClientMessageID: domain.GoalMessageIDPrefix + "opening", SpawnOpeningPrompt: true})
	w.must(err)
	created, err := w.message(boss, "by-person", domain.ConversationMessage{ClientMessageID: domain.GoalMessageIDPrefix + "by-person"})
	w.must(err)
	if created {
		t.Fatal("a repeated client message id was written again")
	}
	if _, err := w.message(boss, "by-person", domain.ConversationMessage{ClientMessageID: domain.GoalMessageIDPrefix + "refused"}); err == nil {
		t.Fatal("a message reusing a stored id was accepted")
	}

	got := map[string]domain.Swarm{}
	for _, s := range w.swarms(domain.SwarmFilter{}) {
		got[s.TurnID] = s
	}
	if len(got) != 5 {
		t.Fatalf("recorded turns = %v, want by-person, by-session, by-token, by-command, foreign-chat", got)
	}
	person := got["by-person"]
	if person.ProjectID != "shop" || person.ClientMessageID != "ao-task-by-person" || person.RecipientSessionID != boss || person.Goal != "do by-person" ||
		person.AskedBySessionID != "" || person.StartedInSessionID != chat || person.StartedInName != "checkout chat" ||
		person.State != domain.SwarmOpen || person.RequestedAt.IsZero() || person.ID == "" || person.Workers == nil {
		t.Fatalf("person goal = %+v", person)
	}
	if s := got["by-session"]; s.AskedBySessionID != manager || s.AskedByName != "release manager" || s.StartedInSessionID != "" || s.StartedFrom != "" {
		t.Fatalf("session goal = %+v", s)
	}
	if s := got["by-token"]; s.StartedInSessionID != "" || s.StartedFrom != "" {
		t.Fatalf("token goal = %+v", s)
	}
	if s := got["by-command"]; s.StartedFrom != domain.SwarmFromCommand || s.Goal != asSent {
		t.Fatalf("command goal = from %q, %d of %d goal bytes", s.StartedFrom, len(s.Goal), len(asSent))
	}
	if s := got["foreign-chat"]; s.StartedInSessionID != "" || s.StartedInName != "" || s.StartedFrom != "" {
		t.Fatalf("a chat of another project or an unknown origin was recorded: %+v", s)
	}

	if n := len(w.swarms(domain.SwarmFilter{SessionID: chat})); n != 1 {
		t.Fatalf("by chat = %d", n)
	}
	if n := len(w.swarms(domain.SwarmFilter{SessionID: manager})); n != 1 {
		t.Fatalf("by asker = %d", n)
	}
	if n := len(w.swarms(domain.SwarmFilter{ProjectID: "other"})); n != 0 {
		t.Fatalf("other project = %d", n)
	}
	if s := w.swarms(domain.SwarmFilter{ClientMessageID: "ao-task-by-session"}); len(s) != 1 || s[0].TurnID != "by-session" {
		t.Fatalf("by message id = %+v", s)
	}
	if n := len(w.swarms(domain.SwarmFilter{State: domain.SwarmDone})); n != 0 {
		t.Fatalf("done = %d", n)
	}
	if s := w.swarms(domain.SwarmFilter{Limit: 1}); len(s) != 1 || s[0].TurnID != "foreign-chat" {
		t.Fatalf("newest first = %+v", s)
	}

	_, err = w.store.ArchiveProject(w.ctx, "shop", w.tick())
	w.must(err)
	if n := len(w.swarms(domain.SwarmFilter{})); n != 0 {
		t.Fatalf("rows left after the project was removed = %d", n)
	}
	// The timestamp repair rewrites archived_at on an archived project.
	w.goal(boss, "late", domain.ConversationMessage{})
	w.must(w.store.UpsertProject(w.ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), RegisteredAt: w.clock, ArchivedAt: w.tick()}))
	if n := len(w.swarms(domain.SwarmFilter{})); n != 1 {
		t.Fatalf("rows left after archived_at was written again = %d", n)
	}
}

func TestASweepEndsASwarmAndCopiesItsWorkers(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	broken := w.session("shop", domain.KindWorker, "broken")
	helper := w.session("shop", domain.KindWorker, "helper")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	for worker, turn := range map[domain.SessionID]string{builder: "build", broken: "break"} {
		_, err := w.message(worker, turn, domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
		w.must(err)
		w.run(turn)
	}
	_, err := w.message(helper, "help", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
	w.must(err)
	_, _, err = w.store.AddSessionArtifacts(w.ctx, builder, []domain.SessionArtifactRegistration{{Path: "report.md"}}, w.tick())
	w.must(err)
	w.store.prs[builder] = []domain.PullRequest{{URL: "https://example.test/pr/1", Number: 1, Title: "Add the pay button", Draft: true}}
	in, cached, out := int64(100), int64(40), int64(7)
	w.store.usage[builder] = []domain.UsageModelAggregate{{ModelID: "model-a", Tokens: domain.UsageTokenMetrics{InputTokens: &in, CachedInputTokens: &cached, OutputTokens: &out},
		Cost: domain.UsageCostAggregate{EventCount: 2, PricedEventCount: 2, PricedTotalNanos: 1_500_000_000}}}

	w.reader.goals[boss] = status("running", "goal", boss, builder, broken)
	w.reader.workers[builder] = status("needs_input", "build", builder)
	w.reader.workers[broken] = domain.TaskStatus{Status: "failed", TurnID: "break", Reason: "out of disk"}
	w.sweep()
	open := w.only()
	if open.State != domain.SwarmOpen || open.EndedAt != nil || len(open.Workers) != 3 {
		t.Fatalf("while a worker asks = %+v", open)
	}
	byName := func(s domain.Swarm) map[string]domain.SwarmWorker {
		out := map[string]domain.SwarmWorker{}
		for _, worker := range s.Workers {
			out[worker.Name] = worker
		}
		return out
	}
	workers := byName(open)
	if got := workers["builder"]; got.State != domain.SwarmWorkerWorking || got.SessionID != builder || got.Agent != "claude-code" {
		t.Fatalf("builder = %+v", got)
	}
	if got := workers["broken"]; got.State != domain.SwarmWorkerFailed || got.Reason != "out of disk" || got.Usage != nil {
		t.Fatalf("broken = %+v", got)
	}
	if got := workers["helper"]; !got.Reused || got.State != "" || got.Usage != nil || len(got.Files) != 0 {
		t.Fatalf("helper = %+v", got)
	}

	w.settle("build", domain.TurnStateCompleted)
	w.answer("goal", "all shipped")
	ended := w.settle("goal", domain.TurnStateCompleted)
	w.clock = w.clock.Add(time.Hour)
	w.restart()
	w.reader.goals[boss] = status("done", "goal", boss, builder, broken)
	w.reader.workers[builder] = status("done", "build", builder)
	w.sweepToEnd()

	done := w.only()
	if done.State != domain.SwarmDone || done.EndedAt == nil || !done.EndedAt.Equal(ended) || done.Result != "all shipped" || done.Reason != "" {
		t.Fatalf("done = %+v, want ended %s", done, ended)
	}
	got := byName(done)["builder"]
	if got.State != domain.SwarmWorkerFinished || !slices.Equal(got.Files, []string{"report.md"}) || !slices.Equal(got.PullRequests, []domain.SwarmPullRequest{{URL: "https://example.test/pr/1", Number: 1, Title: "Add the pay button"}}) {
		t.Fatalf("builder = %+v", got)
	}
	u := got.Usage
	if u == nil || !u.Exact || *u.InputTokens != 100 || *u.CachedInputTokens != 40 || *u.OutputTokens != 7 || u.Model != "model-a" || u.CostUSD == nil || *u.CostUSD != 1.5 {
		t.Fatalf("usage = %+v", u)
	}

	reads := w.reader.reads
	w.reader.goals[boss] = status("running", "goal", boss)
	w.sweep()
	if again := w.only(); again.State != domain.SwarmDone || w.reader.reads != reads {
		t.Fatalf("a settled swarm was read again: %d reads, %+v", w.reader.reads-reads, again)
	}
}

func TestOnlyChangedSwarmsAreReadAgain(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.reader.goals[boss] = status("running", "goal", boss)
	w.sweep()
	w.sweep()
	if w.reader.reads != 1 {
		t.Fatalf("reads with nothing changed = %d, want 1", w.reader.reads)
	}
	w.clock = w.clock.Add(10 * time.Minute)
	w.sweep()
	if w.reader.reads != 2 {
		t.Fatalf("reads after a long quiet = %d, want 2", w.reader.reads)
	}
	w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss)
	w.sweepToEnd()
	if w.reader.reads != 4 || w.only().State != domain.SwarmDone {
		t.Fatalf("reads after the turn ended = %d, %+v", w.reader.reads, w.only())
	}
}

func TestHowASwarmEndsWithoutBeingDone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		press  bool
		by     domain.SessionID
		want   domain.SwarmState
		worker domain.SwarmWorkerState
	}{
		{name: "stopped by a person", press: true, want: domain.SwarmStopped, worker: domain.SwarmWorkerStopped},
		{name: "stopped by a session", press: true, by: "shop-9", want: domain.SwarmStopped, worker: domain.SwarmWorkerStopped},
		{name: "cut off", want: domain.SwarmFailed, worker: domain.SwarmWorkerFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			boss := w.session("shop", domain.KindOrchestrator, "boss")
			builder := w.session("shop", domain.KindWorker, "builder")
			w.goal(boss, "goal", domain.ConversationMessage{})
			w.run("goal")
			_, err := w.message(builder, "build", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
			w.must(err)
			w.run("build")
			for _, session := range []domain.SessionID{boss, builder} {
				if tc.press {
					w.svc.Press(w.ctx, tc.by, session, swarm.Press{})
				}
			}
			w.settle("goal", domain.TurnStateInterrupted)
			w.settle("build", domain.TurnStateInterrupted)
			w.reader.goals[boss] = domain.TaskStatus{Status: "failed", TurnID: "goal", Turns: []string{"goal"}, Reason: "interrupted", SessionIDs: []string{string(boss), string(builder)}}
			w.reader.workers[builder] = domain.TaskStatus{Status: "failed", TurnID: "build", Reason: "interrupted"}
			w.sweep()
			got := w.only()
			if got.State != tc.want || got.StoppedBySessionID != tc.by || got.EndedAt == nil || len(got.Workers) != 1 || got.Workers[0].State != tc.worker {
				t.Fatalf("swarm = %+v", got)
			}
		})
	}
}

// marked lists which of the turns carry a stop mark.
func (w *world) marked(turnIDs ...string) []string {
	w.t.Helper()
	turns, err := w.store.SwarmTurns(w.ctx, turnIDs)
	w.must(err)
	var out []string
	for _, id := range turnIDs {
		if turns[id].StoppedAt != nil {
			out = append(out, id)
		}
	}
	return out
}

func TestAPressMarksOnlyWhatItStops(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "running", domain.ConversationMessage{})
	w.run("running")
	w.goal(boss, "queued", domain.ConversationMessage{})
	w.goal(boss, "other-queued", domain.ConversationMessage{})
	marked := func() []string { return w.marked("running", "queued", "other-queued") }

	w.svc.Press(w.ctx, "", boss, swarm.Press{Turn: "queued"})
	if got := marked(); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("removing one queued goal marked %v", got)
	}
	w.svc.Press(w.ctx, "", boss, swarm.Press{RunningOnly: true})
	if got := marked(); !slices.Equal(got, []string{"running", "queued"}) {
		t.Fatalf("ending the session marked %v", got)
	}
	w.svc.Press(w.ctx, "", boss, swarm.Press{})
	if got := marked(); len(got) != 3 {
		t.Fatalf("Stop marked %v", got)
	}
}

func TestARefusedPressTakesBackOnlyItsOwnMarks(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "running", domain.ConversationMessage{})
	w.run("running")
	w.goal(boss, "queued", domain.ConversationMessage{})

	w.svc.Press(w.ctx, "", boss, swarm.Press{Turn: "queued"})
	w.svc.Press(w.ctx, "", boss, swarm.Press{Turn: "queued"})()
	w.svc.Press(w.ctx, "", boss, swarm.Press{})()
	if got := w.marked("running", "queued"); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("after two refused presses the marks are %v", got)
	}
}

// Two presses can overlap: the one that marked fails because the other one
// already stopped the turn.
func TestARefusedPressKeepsTheMarkOfAStopThatWorked(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "running", domain.ConversationMessage{})
	w.run("running")

	undo := w.svc.Press(w.ctx, "", boss, swarm.Press{})
	w.svc.Press(w.ctx, "", boss, swarm.Press{})
	w.settle("running", domain.TurnStateInterrupted)
	undo()
	if got := w.marked("running"); len(got) != 1 {
		t.Fatalf("marks = %v", got)
	}
}

// The other order: the refusal can come back before the other press's stop has
// ended anything.
func TestARefusedPressKeepsTheMarkAnotherPressReliesOn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second swarm.Press
		refuseSecond  bool
		want          []string
	}{
		{name: "the second press works", want: []string{"running", "queued"}},
		{name: "both are refused", refuseSecond: true},
		{name: "the second removes one queued goal", second: swarm.Press{Turn: "queued"}, want: []string{"queued"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			boss := w.session("shop", domain.KindOrchestrator, "boss")
			w.goal(boss, "running", domain.ConversationMessage{})
			w.run("running")
			w.goal(boss, "queued", domain.ConversationMessage{})

			refuseFirst := w.svc.Press(w.ctx, "", boss, tc.first)
			second := w.svc.Press(w.ctx, "", boss, tc.second)
			refuseFirst()
			if tc.refuseSecond {
				second()
			}
			if got := w.marked("running", "queued"); !slices.Equal(got, tc.want) {
				t.Fatalf("marks = %v, want %v", got, tc.want)
			}
		})
	}
}

// The refused removal of a goal that already ended must leave no mark behind.
func TestCancellingAFailedQueuedGoalLeavesItFailed(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.settle("goal", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "boom", boss)

	w.svc.Press(w.ctx, "", boss, swarm.Press{Turn: "goal"})()
	w.sweep()
	if got := w.only(); got.State != domain.SwarmFailed || got.StoppedBySessionID != "" || len(w.marked("goal")) != 0 {
		t.Fatalf("record = %+v, marks = %v", got, w.marked("goal"))
	}
}

// A chat Stop can keep queued work for the next agent, which then runs it.
func TestAQueuedGoalThatStillRunsLosesTheStopMark(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "running", domain.ConversationMessage{})
	w.run("running")
	w.goal(boss, "kept", domain.ConversationMessage{})
	w.goal(boss, "dropped", domain.ConversationMessage{})

	w.svc.Press(w.ctx, "", boss, swarm.Press{})
	w.settle("running", domain.TurnStateInterrupted)
	w.settle("dropped", domain.TurnStateCancelled)
	w.run("kept")
	if got := w.marked("running", "kept", "dropped"); !slices.Equal(got, []string{"running", "dropped"}) {
		t.Fatalf("marks = %v", got)
	}
}

func TestReplacedAndDeletedSessions(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	next := w.session("shop", domain.KindOrchestrator, "next boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.reader.goals[boss] = status("running", "goal", next, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()
	if got := w.only(); got.RecipientSessionID != next || got.SentToSessionID != boss || got.State != domain.SwarmOpen {
		t.Fatalf("after the replacement = %+v", got)
	}

	w.reader.gone[builder], w.reader.gone[next] = true, true
	w.clock = w.clock.Add(10 * time.Minute)
	w.sweep()
	got := w.only()
	if got.State != domain.SwarmFailed || got.ReasonCode != domain.SwarmReasonGoalSessionDeleted || got.Reason != "" || got.EndedAt == nil || got.SentToSessionID != boss {
		t.Fatalf("deleted manager = %+v", got)
	}
	if len(got.Workers) != 1 || got.Workers[0].SessionID != builder || got.Workers[0].Name != "builder" || got.Workers[0].State != domain.SwarmWorkerFailed {
		t.Fatalf("deleted worker = %+v", got.Workers)
	}
	if worker := got.Workers[0]; worker.ReasonCode != domain.SwarmReasonSessionDeleted || worker.Reason != "" {
		t.Fatalf("deleted worker's reason = %q, %q", worker.ReasonCode, worker.Reason)
	}
}

func TestAWorkerStillBusyAtTheEndIsFollowed(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	peer := w.session("shop", domain.KindWorker, "peer")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	_, err := w.message(builder, "brief", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
	w.must(err)
	w.run("brief")
	w.settle("goal", domain.TurnStateFailed)
	_, err = w.message(builder, "person", domain.ConversationMessage{})
	w.must(err)
	w.reader.goals[boss] = domain.TaskStatus{Status: "failed", TurnID: "goal", Turns: []string{"goal"}, Reason: "provider gave up", SessionIDs: []string{string(boss), string(builder)}}
	w.reader.workers[builder] = status("running", "brief", builder)
	w.sweep()
	got := w.only()
	if got.State != domain.SwarmFailed || got.Reason != "provider gave up" || got.Workers[0].State != domain.SwarmWorkerWorking {
		t.Fatalf("ended with a busy worker = %+v", got)
	}

	n := int64(5)
	w.store.usage[builder] = []domain.UsageModelAggregate{{ModelID: "model-a", Tokens: domain.UsageTokenMetrics{InputTokens: &n, OutputTokens: &n}}}
	w.settle("brief", domain.TurnStateCompleted)
	w.reader.workers[builder] = status("done", "brief", builder)
	w.clock = w.clock.Add(time.Minute)
	w.sweep()
	got = w.only()
	worker := got.Workers[0]
	if worker.State != domain.SwarmWorkerFinished || worker.Usage == nil {
		t.Fatalf("followed worker = %+v", worker)
	}
	if u := worker.Usage; u.Exact || !slices.Equal(u.InexactReasons, []domain.SwarmInexactReason{domain.SwarmInexactMissingCounts}) || u.CachedInputTokens != nil {
		t.Fatalf("a missing count read as exact: %+v", u)
	}

	_, err = w.message(builder, "aside", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(peer)})
	w.must(err)
	cached := int64(1)
	w.store.usage[builder][0].Tokens.CachedInputTokens = &cached
	other := w.session("shop", domain.KindOrchestrator, "second")
	w.goal(other, "second-goal", domain.ConversationMessage{})
	w.reader.goals[other] = status("done", "second-goal", other, builder)
	w.sweep()
	second := w.swarms(domain.SwarmFilter{ClientMessageID: "ao-task-second-goal"})[0]
	if u := second.Workers[0].Usage; u == nil || u.Exact || !slices.Equal(u.InexactReasons, []domain.SwarmInexactReason{domain.SwarmInexactOtherWork}) {
		t.Fatalf("work sent from outside the goal read as exact: %+v", u)
	}
}

func TestAStartThatNeverStartedIsNamedByCode(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.store.tasks["goal"] = []domain.BacklogTask{
		{ID: "task-1", Name: "silent", Status: domain.BacklogExpired},
		{ID: "task-2", Name: "refused", Status: domain.BacklogFailed, ErrorMessage: "no such model"},
	}
	w.reader.goals[boss] = status("running", "goal", boss)
	w.sweep()
	got := w.only().Workers
	if len(got) != 2 {
		t.Fatalf("workers = %+v", got)
	}
	for i, reason := range []string{"", "no such model"} {
		if got[i].State != domain.SwarmWorkerFailed || got[i].ReasonCode != domain.SwarmReasonNeverStarted || got[i].Reason != reason {
			t.Errorf("%s = %+v", got[i].Name, got[i])
		}
	}
}

func TestATerminalWorkerWithSubagentsSaysWhyItsTotalIsNotExact(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	n := int64(5)
	w.store.usage[builder] = []domain.UsageModelAggregate{{ModelID: "model-a", Tokens: domain.UsageTokenMetrics{InputTokens: &n, CachedInputTokens: &n, OutputTokens: &n}}}
	w.store.terminal[builder], w.store.subagents[builder] = true, 2
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()
	u := w.only().Workers[0].Usage
	want := []domain.SwarmInexactReason{domain.SwarmInexactUnrecordedMessages, domain.SwarmInexactSubagents}
	if u == nil || u.Exact || !slices.Equal(u.InexactReasons, want) {
		t.Fatalf("usage = %+v", u)
	}
}

// retry sends a failed turn again, as Retry and an automatic resume do.
func (w *world) retry(to domain.SessionID, turn, of string) {
	w.t.Helper()
	msg := domain.ConversationMessage{ID: "message-" + turn, Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: "again"}
	created, err := w.store.AppendRetryUserMessage(w.ctx, w.convs[to], to, "generation", msg, turn, of, w.tick())
	w.must(err)
	if !created {
		w.t.Fatalf("retry %s was not written", turn)
	}
}

// work is a turn a sender puts into a session's chat and the agent picks up.
func (w *world) work(to, sender domain.SessionID, turn string) {
	w.t.Helper()
	_, err := w.message(to, turn, domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(sender)})
	w.must(err)
	w.run(turn)
}

func (w *world) reopened() domain.Swarm {
	w.t.Helper()
	got := w.only()
	if got.State != domain.SwarmOpen || got.EndedAt != nil || got.Reason != "" || got.ReasonCode != "" || got.StoppedBySessionID != "" {
		w.t.Fatalf("not reopened = %+v", got)
	}
	return got
}

func failed(turn, reason string, sessions ...domain.SessionID) domain.TaskStatus {
	out := status("failed", turn, sessions...)
	out.Turns, out.Reason = []string{turn}, reason
	return out
}

func TestAWorkersOwnWorkersAreFollowed(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.spawn("shop", domain.KindWorker, "older", builder)
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()

	// Nothing else changes: the new sessions alone must bring the record back.
	tester := w.spawn("shop", domain.KindWorker, "tester", builder)
	w.spawn("other", domain.KindWorker, "elsewhere", builder)
	w.spawn("shop", domain.KindSubagent, "helper", builder)
	deeper := w.spawn("shop", domain.KindWorker, "deeper", tester)
	w.reader.workers[tester] = status("running", "test", tester)
	w.reader.workers[deeper] = status("done", "dig", deeper)
	n := int64(5)
	for _, id := range []domain.SessionID{builder, tester} {
		w.store.usage[id] = []domain.UsageModelAggregate{{ModelID: "model-a", Tokens: domain.UsageTokenMetrics{InputTokens: &n, CachedInputTokens: &n, OutputTokens: &n}}}
	}
	w.work(tester, builder, "brief")
	w.work(builder, tester, "answer")
	w.clock = w.clock.Add(time.Minute)
	w.sweep()
	listed := func(s domain.Swarm) map[domain.SessionID]domain.SessionID {
		out := map[domain.SessionID]domain.SessionID{}
		for _, worker := range s.Workers {
			out[worker.SessionID] = worker.StartedBySessionID
		}
		return out
	}
	want := map[domain.SessionID]domain.SessionID{builder: "", tester: builder, deeper: tester}
	got := w.only()
	if !maps.Equal(listed(got), want) {
		t.Fatalf("workers = %+v", got.Workers)
	}
	for _, worker := range got.Workers {
		if worker.Usage != nil && !worker.Usage.Exact {
			t.Errorf("%s: a message between a worker and its own worker is this goal's work: %+v", worker.Name, worker.Usage)
		}
	}

	done := w.settle("goal", domain.TurnStateCompleted)
	w.spawn("shop", domain.KindWorker, "between", builder)
	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.reader.workers[builder] = status("done", "build", builder)
	w.clock = w.clock.Add(10 * time.Minute)
	w.sweepToEnd()
	got = w.only()
	if got.State != domain.SwarmDone || got.EndedAt == nil || !got.EndedAt.Equal(done) || !maps.Equal(listed(got), want) {
		t.Fatalf("at the end = %+v", got)
	}

	w.spawn("shop", domain.KindWorker, "late", tester)
	w.reader.workers[tester] = status("done", "test", tester)
	w.clock = w.clock.Add(10 * time.Minute)
	w.sweep()
	got = w.only()
	if !maps.Equal(listed(got), want) || !got.EndedAt.Equal(done) {
		t.Fatalf("after the end = %+v", got)
	}
	for _, worker := range got.Workers {
		if worker.State != domain.SwarmWorkerFinished {
			t.Errorf("%s = %q", worker.Name, worker.State)
		}
	}
}

// A manager gets a worker's reports; the swarm still counts who was started for its goal.
func TestAWorkerGivenAnotherManagerStaysInItsSwarm(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	manager := w.session("shop", domain.KindWorker, "release manager")
	guest := w.spawn("shop", domain.KindWorker, "guest", manager)
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	tester := w.spawn("shop", domain.KindWorker, "tester", builder)
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.reader.workers[tester] = status("running", "test", tester)

	for worker, to := range map[domain.SessionID]domain.SessionID{builder: manager, tester: manager, guest: builder} {
		_, err := w.store.ChangeSessionManager(w.ctx, domain.ManagerChange{Worker: worker, Manager: to, At: w.tick(), NoticeID: "move-" + string(worker)})
		w.must(err)
	}
	w.sweep()

	listed := map[domain.SessionID]domain.SessionID{}
	for _, worker := range w.only().Workers {
		listed[worker.SessionID] = worker.StartedBySessionID
	}
	if want := (map[domain.SessionID]domain.SessionID{builder: "", tester: builder}); !maps.Equal(listed, want) {
		t.Fatalf("workers = %v, want %v", listed, want)
	}
}

func TestAWorkerThatWasOnlySteeredIsReused(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("shop", domain.KindOrchestrator, "outsider")
	// Each is in the middle of work of its own when the goal is sent.
	busy := w.session("shop", domain.KindWorker, "busy")
	queued := w.session("shop", domain.KindWorker, "queued")
	early := w.session("shop", domain.KindWorker, "early")
	late := w.session("shop", domain.KindWorker, "late")
	unasked := w.session("shop", domain.KindWorker, "unasked")
	elsewhere := w.session("other", domain.KindWorker, "elsewhere")
	for _, worker := range []domain.SessionID{busy, queued, early, late, unasked, elsewhere} {
		_, err := w.message(worker, "own-"+string(worker), domain.ConversationMessage{})
		w.must(err)
		w.run("own-" + string(worker))
	}

	w.goal(boss, "goal", domain.ConversationMessage{})
	w.steer(early, boss, "own-"+string(early), "too-soon", "before the goal ran")
	w.run("goal")
	w.steer(busy, boss, "own-"+string(busy), "to-busy", "also this")
	w.steer(unasked, outsider, "own-"+string(unasked), "from-outside", "not this goal")
	w.steer(elsewhere, boss, "own-"+string(elsewhere), "abroad", "another project")
	// A queued message that is then sent as a steer keeps its message row.
	w.say(boss, queued, "waiting", "queued for later")
	w.activity(queued, "own-"+string(queued), "promoted", domain.ActivityKindSystem, domain.ActivityStatusCompleted, "steer", "",
		map[string]any{"event": "steer", "text": "queued for later", "senderSessionId": boss, "sourceTurnId": "waiting"})
	w.settle("goal", domain.TurnStateCompleted)
	w.steer(late, boss, "own-"+string(late), "too-late", "after the goal")

	w.reader.goals[boss] = status("done", "goal", boss)
	w.sweep()

	var names []string
	for _, worker := range w.only().Workers {
		names = append(names, worker.Name)
		// A steered worker reads exactly like one that was sent a message.
		if !worker.Reused || worker.State != "" || worker.Usage != nil {
			t.Errorf("%s = %+v, want a reused worker", worker.Name, worker)
		}
	}
	if want := []string{"busy", "queued"}; !slices.Equal(names, want) {
		t.Fatalf("workers = %q, want %q", names, want)
	}
}

func TestASteerAloneReachesAnOpenSwarmAndItsFinalRecord(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	first := w.session("shop", domain.KindWorker, "first")
	last := w.session("shop", domain.KindWorker, "last")
	for _, worker := range []domain.SessionID{first, last} {
		_, err := w.message(worker, "own-"+string(worker), domain.ConversationMessage{})
		w.must(err)
		w.run("own-" + string(worker))
	}
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.reader.goals[boss] = status("running", "goal", boss)
	w.sweep()
	reused := func() []string {
		var names []string
		for _, worker := range w.only().Workers {
			if worker.Reused {
				names = append(names, worker.Name)
			}
		}
		return names
	}

	w.steer(first, boss, "own-"+string(first), "one", "also this")
	// A steer changes nothing the sweep watches, so the timed re-read finds it.
	w.clock = w.clock.Add(5 * time.Minute)
	w.sweep()
	if got := w.only(); got.State != domain.SwarmOpen || !slices.Equal(reused(), []string{"first"}) {
		t.Fatalf("open swarm = %s, workers %+v", got.State, got.Workers)
	}

	// Steered last thing: only the goal's turn ending brings the sweep back.
	w.steer(last, boss, "own-"+string(last), "two", "and this")
	w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss)
	w.sweepToEnd()
	if got := w.only(); got.State != domain.SwarmDone || !slices.Equal(reused(), []string{"first", "last"}) {
		t.Fatalf("final record = %s, workers %+v", got.State, got.Workers)
	}
}

func TestARetriedGoalIsFollowedAgain(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.settle("goal", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "provider gave up", boss)
	w.sweep()

	w.retry(boss, "again", "goal")
	w.reopened()
	w.run("again")
	w.settle("again", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("again", "provider gave up", boss)
	w.sweep()
	if got := w.only(); got.State != domain.SwarmFailed {
		t.Fatalf("a failed retry = %+v", got)
	}

	w.retry(boss, "third", "again")
	w.reopened()
	w.run("third")
	done := w.settle("third", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "third", boss)
	w.sweepToEnd()
	if got := w.only(); got.State != domain.SwarmDone || got.EndedAt == nil || !got.EndedAt.Equal(done) {
		t.Fatalf("after the retry finished = %+v", got)
	}
}

func TestRetryingAReportTurnReopensItsFailedSwarm(t *testing.T) {
	for _, origin := range []domain.MessageOrigin{domain.MessageOriginAutomation, domain.MessageOriginHuman} {
		t.Run(string(origin), func(t *testing.T) {
			w := newWorld(t)
			boss := w.session("shop", domain.KindOrchestrator, "boss")
			w.goal(boss, "goal", domain.ConversationMessage{})
			w.run("goal")
			builder := w.spawn("shop", domain.KindWorker, "builder", boss)
			w.spawned(boss, "goal", builder)
			w.work(builder, boss, "build")
			w.settle("goal", domain.TurnStateCompleted)
			w.settle("build", domain.TurnStateCompleted)
			w.delivered(builder, "report")
			_, err := w.message(boss, "report", domain.ConversationMessage{Origin: origin})
			w.must(err)
			w.run("report")
			w.settle("report", domain.TurnStateFailed)
			w.reader.workers[builder] = status("done", "build", builder)
			w.reader.goals[boss] = failed("report", "provider gave up", boss, builder)
			w.sweep()
			if got := w.only(); got.State != domain.SwarmFailed {
				t.Fatalf("before retry = %+v", got)
			}

			prompt, err := w.store.RetryPrompt(w.ctx, w.convs[boss], "report")
			w.must(err)
			_, err = w.store.AppendRetryUserMessage(w.ctx, w.convs[boss], boss, "generation",
				domain.ConversationMessage{ID: "message-again", Role: domain.MessageRoleUser, Origin: prompt.Origin, AuthoredByUser: prompt.AuthoredByUser, Text: prompt.Text},
				"again", "report", w.tick())
			w.must(err)
			w.run("again")
			w.ask(boss, "again", "question", domain.ActivityKindUserInput)
			w.reader.goals[boss] = status("needs_input", "again", boss, builder)
			w.sweep()
			w.reopened()

			w.resolve(boss, "question")
			done := w.settle("again", domain.TurnStateCompleted)
			w.reader.goals[boss] = status("done", "again", boss, builder)
			w.sweepToEnd()
			if got := w.only(); got.State != domain.SwarmDone || got.EndedAt == nil || !got.EndedAt.Equal(done) {
				t.Fatalf("after retry = %+v", got)
			}
		})
	}
}

func TestARetriedWorkerReopensItsFailedRecord(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	first := w.session("shop", domain.KindWorker, "first")
	second := w.session("shop", domain.KindWorker, "second")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.work(first, boss, "a")
	w.work(second, boss, "b")
	w.settle("goal", domain.TurnStateCompleted)
	w.settle("a", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "worker failed", boss, first, second)
	w.reader.workers[first] = status("failed", "a", first)
	w.reader.workers[second] = status("running", "b", second)
	w.sweep()
	if got := w.only(); got.State != domain.SwarmFailed {
		t.Fatalf("before the retry = %+v", got)
	}

	w.retry(first, "a-again", "a")
	w.reopened()
	w.run("a-again")
	w.reader.goals[boss] = status("running", "goal", boss, first, second)
	w.reader.workers[first] = status("running", "a-again", first)
	w.sweep()
	if got := w.reopened(); got.Workers[0].State != domain.SwarmWorkerWorking {
		t.Fatalf("retried worker = %+v", got.Workers)
	}

	w.settle("b", domain.TurnStateCompleted)
	done := w.settle("a-again", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss, first, second)
	w.reader.workers[first] = status("done", "a-again", first)
	w.reader.workers[second] = status("done", "b", second)
	w.sweepToEnd()
	got := w.only()
	if got.State != domain.SwarmDone || got.EndedAt == nil || !got.EndedAt.Equal(done) || got.Workers[0].State != domain.SwarmWorkerFinished {
		t.Fatalf("after the retry finished = %+v", got)
	}
}

func TestARetryReopensOnlyItsOwnRecord(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	tester := w.spawn("shop", domain.KindWorker, "tester", builder)
	w.work(builder, boss, "build")
	w.work(tester, builder, "test")
	w.settle("goal", domain.TurnStateFailed)
	w.settle("build", domain.TurnStateFailed)
	w.settle("test", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "boom", boss, builder)
	w.reader.workers[builder] = status("failed", "build", builder)
	w.reader.workers[tester] = status("failed", "test", tester)
	w.sweep()

	_, err := w.message(boss, "chat", domain.ConversationMessage{})
	w.must(err)
	w.run("chat")
	w.settle("chat", domain.TurnStateFailed)
	w.retry(boss, "chat-again", "chat")
	if got := w.only(); got.State != domain.SwarmFailed || got.EndedAt == nil {
		t.Fatalf("after unrelated work was retried = %+v", got)
	}
	// The worker's own worker is one of the record's too.
	w.retry(tester, "test-again", "test")
	w.reopened()
}

// spawned records in by's turn that it started child, as a spawn does.
func (w *world) spawned(by domain.SessionID, turn string, child domain.SessionID) {
	w.t.Helper()
	item := "ao-action:session.spawned:" + string(child)
	w.must(w.store.UpsertActivity(w.ctx, w.convs[by], "provider-"+turn, domain.ConversationActivity{
		ID: item, ProviderItemID: item, Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
		Summary: "Spawned an agent", Detail: []byte(`{"action":"session.spawned","targetSessionId":"` + string(child) + `"}`),
	}, w.tick()))
}

// delivered records that from's report reached the goal's session in turn.
func (w *world) delivered(from domain.SessionID, turn string) {
	w.t.Helper()
	at := w.tick()
	report, err := w.store.CreateReport(w.ctx, domain.ReportRecord{
		ID: "report-" + turn, SessionID: from, ProjectID: "shop", Message: "look at this",
		CreatedAt: at, DeliveryState: domain.ReportPending, AvailableAt: at, RepeatCount: 1,
	})
	w.must(err)
	_, _, err = w.store.ClaimReport(w.ctx, report.ID, turn, at)
	w.must(err)
	n, err := w.store.AcknowledgeReportBatch(w.ctx, "shop", turn, at, turn)
	w.must(err)
	if n != 1 {
		w.t.Fatalf("delivered %d reports, want 1", n)
	}
}

// queued records that turn queued the start that became worker.
func (w *world) queued(turn string, worker domain.SessionID) {
	w.t.Helper()
	at := w.tick()
	task, err := w.store.EnqueueBacklogTask(w.ctx, domain.BacklogTask{
		ID: "task-1", ProjectID: "shop", Name: "later", Prompt: "do it", OriginTurnID: turn, CreatedAt: at,
	})
	w.must(err)
	_, claimed, err := w.store.ClaimBacklogQueueHead(w.ctx, "shop", at, at.Add(time.Minute), task.ID)
	w.must(err)
	running, err := w.store.MarkBacklogTaskRunning(w.ctx, task.ID, worker, at)
	w.must(err)
	if !claimed || !running {
		w.t.Fatalf("queued start: claimed %v, running %v", claimed, running)
	}
}

// failedRecord is a record that ended failed with one worker listed.
func failedRecord(t *testing.T) (w *world, boss, builder domain.SessionID) {
	w = newWorld(t)
	boss = w.session("shop", domain.KindOrchestrator, "boss")
	builder = w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.work(builder, boss, "build")
	w.settle("goal", domain.TurnStateCompleted)
	w.settle("build", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "worker failed", boss, builder)
	w.reader.workers[builder] = status("failed", "build", builder)
	w.sweep()
	return w, boss, builder
}

// The next reading would list these workers, so a retry before it must not be lost.
func TestARetryOfAWorkerTheRecordDoesNotListYetReopensIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(w *world, boss, builder, late domain.SessionID)
	}{
		{name: "started in a report turn", start: func(w *world, boss, builder, late domain.SessionID) {
			w.delivered(builder, "report")
			w.work(boss, "", "report")
			w.spawned(boss, "report", late)
			w.settle("report", domain.TurnStateCompleted)
		}},
		{name: "started in a retried report turn", start: func(w *world, boss, builder, late domain.SessionID) {
			w.delivered(builder, "report")
			w.work(boss, "", "report")
			w.settle("report", domain.TurnStateFailed)
			w.retry(boss, "report-again", "report")
			w.run("report-again")
			w.spawned(boss, "report-again", late)
			w.settle("report-again", domain.TurnStateCompleted)
		}},
		{name: "started with no turn running after the goal's", start: func(w *world, boss, _, late domain.SessionID) {
			item := "ao-action:session.spawned:" + string(late)
			w.must(w.store.UpsertActivity(w.ctx, w.convs[boss], "", domain.ConversationActivity{
				ID: item, ProviderItemID: item, Kind: domain.ActivityKindAOAction, Status: domain.ActivityStatusCompleted,
				Summary: "Spawned an agent", Detail: []byte(`{"action":"session.spawned","originTurnId":"goal","targetSessionId":"` + string(late) + `"}`),
			}, w.tick()))
		}},
		{name: "queued by the goal", start: func(w *world, _, _, late domain.SessionID) {
			w.queued("goal", late)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, boss, builder := failedRecord(t)
			late := w.session("shop", domain.KindWorker, "late")
			tc.start(w, boss, builder, late)
			w.work(late, boss, "more")
			w.settle("more", domain.TurnStateFailed)
			if got := w.only(); got.State != domain.SwarmFailed || len(got.Workers) != 1 {
				t.Fatalf("before the retry = %+v", got)
			}

			w.retry(late, "more-again", "more")
			w.reopened()
		})
	}
}

func TestARetryOfAWorkerStartedForOtherWorkReopensNothing(t *testing.T) {
	w, boss, _ := failedRecord(t)
	other := w.session("shop", domain.KindWorker, "other")
	w.work(boss, "", "chat")
	w.spawned(boss, "chat", other)
	w.settle("chat", domain.TurnStateCompleted)
	w.work(other, boss, "else")
	w.settle("else", domain.TurnStateFailed)

	w.retry(other, "else-again", "else")
	if got := w.only(); got.State != domain.SwarmFailed || got.EndedAt == nil {
		t.Fatalf("after unrelated work was retried = %+v", got)
	}
}

// The reading that first finds the worker began before the retry, so it must
// not save the record as ended again.
func TestARetryWhileAnEndedRecordFindsTheWorkerIsNotOverwritten(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.settle("goal", domain.TurnStateCompleted)
	// A worker still working keeps the ended record followed.
	w.reader.goals[boss] = failed("goal", "worker failed", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()
	late := w.session("shop", domain.KindWorker, "late")
	w.queued("goal", late)
	w.work(late, boss, "more")
	w.settle("more", domain.TurnStateFailed)
	w.clock = w.clock.Add(10 * time.Minute)

	w.reader.goals[boss] = failed("goal", "worker failed", boss, builder, late)
	w.reader.workers[late] = status("failed", "more", late)
	w.reader.during = func() {
		w.retry(late, "more-again", "more")
		w.reader.workers[late] = status("running", "more-again", late)
	}
	w.sweep()
	w.reopened()
}

func TestOnlyTheGoalsRetryReopensAStoppedRecord(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.work(builder, boss, "build")
	w.svc.Press(w.ctx, "shop-9", boss, swarm.Press{})
	w.settle("goal", domain.TurnStateInterrupted)
	w.settle("build", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "interrupted", boss, builder)
	w.reader.workers[builder] = status("failed", "build", builder)
	w.sweep()

	w.retry(builder, "build-again", "build")
	if got := w.only(); got.State != domain.SwarmStopped {
		t.Fatalf("after a worker's retry = %+v", got)
	}
	w.retry(boss, "goal-again", "goal")
	w.reopened()
}

func TestARetryDuringAReadIsNotOverwritten(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.settle("goal", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "boom", boss)
	w.reader.during = func() { w.retry(boss, "again", "goal") }
	w.sweep()
	w.reopened()
}

// The retried worker is one the same reading found, so nothing saved names it yet.
func TestARetryOfANewlyFoundWorkerIsNotOverwritten(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	worker := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.work(worker, boss, "build")
	w.settle("goal", domain.TurnStateCompleted)
	w.settle("build", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("goal", "worker failed", boss, worker)
	w.reader.workers[worker] = status("failed", "build", worker)
	w.reader.during = func() {
		w.retry(worker, "again", "build")
		w.reader.goals[boss] = status("running", "goal", boss, worker)
		w.reader.workers[worker] = status("running", "again", worker)
	}
	w.sweep()
	w.reopened()
}

// The reading found who holds the goal now, so its retries are not counted yet.
func TestARetryOnAReplacementHolderIsNotOverwritten(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	next := w.session("shop", domain.KindOrchestrator, "next boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.work(next, "", "moved")
	w.settle("moved", domain.TurnStateFailed)
	w.reader.goals[boss] = failed("moved", "boom", next)
	w.reader.during = func() {
		w.retry(next, "again", "moved")
		w.reader.goals[boss] = status("running", "again", next)
	}
	w.sweep()
	w.reopened()
}

func TestAGoalThatCannotBeReadIsNotRetriedEveryMinute(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.reader.fail[boss] = errors.New("the session is in a terminal")
	// Each step: how long after the last sweep, the reads so far, and whether it warns.
	for i, step := range []struct {
		after time.Duration
		reads int
		warns bool
	}{{0, 1, true}, {time.Minute, 1, false}, {10 * time.Minute, 2, false}, {10 * time.Minute, 3, true}} {
		if i == 3 {
			w.reader.fail[boss] = errors.New("something else")
		}
		w.clock = w.clock.Add(step.after)
		if err := w.svc.Sweep(w.ctx); (err != nil) != step.warns || w.reader.reads != step.reads {
			t.Fatalf("step %d: reads = %d, error = %v", i, w.reader.reads, err)
		}
	}
}

func TestASessionReadsOnlyItsOwnProject(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("other", domain.KindWorker, "outsider")
	w.goal(boss, "goal", domain.ConversationMessage{})

	for caller, want := range map[domain.SessionID]int{boss: 1, outsider: 0, "no-such-session": 0} {
		for _, project := range []domain.ProjectID{"", "shop"} {
			page, err := w.svc.List(w.ctx, caller, domain.SwarmFilter{ProjectID: project}, "")
			got := page.Swarms
			w.must(err)
			if len(got) != want || got == nil {
				t.Fatalf("%s reading %q = %d swarms (%v), want %d", caller, project, len(got), got == nil, want)
			}
		}
	}
}

func TestAWorkerThatJoinsAfterTheEndIsRead(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	helper := w.session("shop", domain.KindWorker, "helper")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	_, err := w.message(helper, "ask", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
	w.must(err)
	w.settle("goal", domain.TurnStateFailed)
	ended := domain.TaskStatus{Status: "failed", TurnID: "goal", Turns: []string{"goal"}, SessionIDs: []string{string(boss), string(builder)}}
	w.reader.goals[boss] = ended
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()

	late := w.session("shop", domain.KindWorker, "late")
	w.store.prs[late] = []domain.PullRequest{{URL: "https://example.test/pr/2"}}
	ended.SessionIDs = append(ended.SessionIDs, string(helper), string(late))
	w.reader.goals[boss] = ended
	// The last working one finishes in the same pass, so nothing reads the row again.
	for _, worker := range []domain.SessionID{builder, helper, late} {
		w.reader.workers[worker] = status("done", "work", worker)
	}
	w.clock = w.clock.Add(10 * time.Minute)
	w.sweep()

	got := w.only()
	if len(got.Workers) != 3 {
		t.Fatalf("workers = %+v", got.Workers)
	}
	for _, worker := range got.Workers {
		if worker.State != domain.SwarmWorkerFinished || worker.Reused {
			t.Errorf("%s = state %q, reused %v", worker.Name, worker.State, worker.Reused)
		}
		if worker.SessionID == late && len(worker.PullRequests) != 1 {
			t.Errorf("late worker's pull requests = %v", worker.PullRequests)
		}
	}
}

// remove deletes a session for good, as a permanent delete does: what the record
// keeps of it is copied first.
func (w *world) remove(id domain.SessionID) {
	w.t.Helper()
	w.svc.CopyBeforeDelete(w.ctx, id)
	w.drop(id)
}

// drop takes a session's rows away, with nothing copied first.
func (w *world) drop(id domain.SessionID) {
	w.t.Helper()
	rec, _, err := w.store.GetSession(w.ctx, id)
	w.must(err)
	rec.IsTerminated = true
	w.must(w.store.UpdateSession(w.ctx, rec))
	deleted, err := w.store.DeleteTerminatedSession(w.ctx, id)
	w.must(err)
	if !deleted {
		w.t.Fatalf("session %s was not deleted", id)
	}
	w.reader.gone[id] = true
	delete(w.store.prs, id)
	delete(w.store.usage, id)
	delete(w.store.timed, id)
}

// done makes a worker finished, with something to copy.
func (w *world) done(worker domain.SessionID, turn string) {
	w.t.Helper()
	_, _, err := w.store.AddSessionArtifacts(w.ctx, worker, []domain.SessionArtifactRegistration{{Path: "report.md"}}, w.tick())
	w.must(err)
	w.store.prs[worker] = []domain.PullRequest{{URL: "https://example.test/pr/1", Number: 1, Title: "Add the pay button"}}
	n := int64(5)
	w.store.usage[worker] = []domain.UsageModelAggregate{{ModelID: "model-a", Tokens: domain.UsageTokenMetrics{InputTokens: &n, CachedInputTokens: &n, OutputTokens: &n}}}
	w.settle(turn, domain.TurnStateCompleted)
	w.reader.workers[worker] = status("done", turn, worker)
}

func (w *world) kept(id domain.SessionID) domain.SwarmWorker {
	w.t.Helper()
	got := w.only()
	at := slices.IndexFunc(got.Workers, func(worker domain.SwarmWorker) bool { return worker.SessionID == id })
	if at < 0 {
		w.t.Fatalf("%s is not listed: %+v", id, got.Workers)
	}
	return got.Workers[at]
}

func wholeRecord(t *testing.T, got domain.SwarmWorker) {
	t.Helper()
	if got.State != domain.SwarmWorkerFinished || got.ReasonCode != "" || !slices.Equal(got.Files, []string{"report.md"}) ||
		len(got.PullRequests) != 1 || got.Usage == nil || *got.Usage.OutputTokens != 5 {
		t.Fatalf("deleted worker = %+v", got)
	}
}

// busyRecord is a swarm that failed while both its workers were still at work.
func busyRecord(t *testing.T) (w *world, builder, peer domain.SessionID) {
	t.Helper()
	w = newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder = w.session("shop", domain.KindWorker, "builder")
	peer = w.session("shop", domain.KindWorker, "peer")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	for worker, turn := range map[domain.SessionID]string{builder: "build", peer: "check"} {
		_, err := w.message(worker, turn, domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
		w.must(err)
		w.run(turn)
		w.reader.workers[worker] = status("running", turn, worker)
	}
	w.settle("goal", domain.TurnStateFailed)
	w.reader.goals[boss] = domain.TaskStatus{Status: "failed", TurnID: "goal", Turns: []string{"goal"}, Reason: "provider gave up",
		SessionIDs: []string{string(boss), string(builder), string(peer)}}
	w.sweep()
	return w, builder, peer
}

func TestAWorkerDeletedBeforeTheNextReadKeepsItsRecord(t *testing.T) {
	w, builder, _ := busyRecord(t)
	w.done(builder, "build")
	w.remove(builder)
	wholeRecord(t, w.kept(builder))
	w.clock = w.clock.Add(time.Minute)
	w.sweep()
	wholeRecord(t, w.kept(builder))
}

func TestAReadingTakenBeforeTheCopyDoesNotReplaceIt(t *testing.T) {
	w, builder, peer := busyRecord(t)
	w.clock = w.clock.Add(time.Minute)
	w.done(peer, "check")
	w.reader.during = func() {
		w.done(builder, "build")
		w.remove(builder)
	}
	w.sweep()
	wholeRecord(t, w.kept(builder))
	// The dropped reading is not remembered as made, so the next sweep reads again.
	w.sweep()
	wholeRecord(t, w.kept(builder))
	if got := w.kept(peer); got.State != domain.SwarmWorkerFinished {
		t.Fatalf("peer after the next sweep = %+v", got)
	}
}

func TestADeleteDoesNotReadAgainAWorkerTheEndedRecordHasFinished(t *testing.T) {
	w, builder, _ := busyRecord(t)
	w.done(builder, "build")
	w.clock = w.clock.Add(time.Minute)
	w.sweep()
	// Later work, which is not this goal's.
	w.used(builder, w.again(builder), spent("model-a", 900, 0))
	w.reader.workers[builder] = status("running", "later", builder)
	w.remove(builder)
	wholeRecord(t, w.kept(builder))
}

func TestACopyThatCannotBeTakenLeavesTheRecordAndReturns(t *testing.T) {
	w, builder, _ := busyRecord(t)
	before := w.kept(builder)
	w.done(builder, "build")
	w.reader.fail[builder] = errors.New("the task status cannot be read")
	started := time.Now()
	w.svc.CopyBeforeDelete(w.ctx, builder)
	if got := w.kept(builder); got.State != before.State || len(got.Files) != 0 {
		t.Fatalf("a failed copy changed the record: %+v", got)
	}
	// The reader is told when to give up, so a read that hangs cannot hold the delete.
	if w.reader.deadline.IsZero() || w.reader.deadline.Sub(started) > 6*time.Second {
		t.Fatalf("the copy's read had until %s", w.reader.deadline)
	}
}

// The delete's caller may be allowed to read less than the record keeps.
func TestTheCopyIsNotReadAsTheDeletesCaller(t *testing.T) {
	w, builder, _ := busyRecord(t)
	w.done(builder, "build")
	w.reader.caller = nil
	w.svc.CopyBeforeDelete(context.WithValue(w.ctx, callerKey{}, "an agent token"), builder)
	if w.reader.caller != nil {
		t.Fatalf("the copy was read as %v", w.reader.caller)
	}
	wholeRecord(t, w.kept(builder))
}

// A copy behind another gives up with its limit, so its delete goes on.
func TestACopyDoesNotWaitForAnotherPastItsLimit(t *testing.T) {
	w, builder, peer := busyRecord(t)
	w.done(builder, "build")
	w.done(peer, "check")
	held, release := make(chan struct{}), make(chan struct{})
	w.reader.hold = func() {
		close(held)
		<-release
	}
	first, second := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(first)
		w.svc.CopyBeforeDelete(w.ctx, builder)
	}()
	<-held
	swarm.SetCopyLimit(w.svc, 50*time.Millisecond)
	go func() {
		defer close(second)
		w.svc.CopyBeforeDelete(w.ctx, peer)
	}()
	select {
	case <-second:
	case <-time.After(3 * time.Second):
		t.Error("the second copy waited for the first past its limit")
	}
	close(release)
	<-first
	<-second
	wholeRecord(t, w.kept(builder))
}

// A delete removes a worker's subagents before the worker, and a sweep can read
// in between.
func TestAReadingAfterTheSubagentsAreDeletedKeepsTheTotalInexact(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	builder := w.session("shop", domain.KindWorker, "builder")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	_, err := w.message(builder, "build", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
	w.must(err)
	w.run("build")
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()
	w.store.subagents[builder] = 1
	w.done(builder, "build")
	w.svc.CopyBeforeDelete(w.ctx, builder)

	w.store.subagents[builder] = 0
	n := int64(9)
	w.store.usage[builder][0].Tokens.OutputTokens = &n
	w.clock = w.clock.Add(time.Minute)
	w.sweep()
	u := w.kept(builder).Usage
	if u == nil || *u.OutputTokens != 9 || u.Exact || !slices.Equal(u.InexactReasons, []domain.SwarmInexactReason{domain.SwarmInexactSubagents}) {
		t.Fatalf("usage after the subagents went = %+v", u)
	}
}

// A retry can reopen the record between the copy's reading and its save.
func TestARetryDuringTheCopyDoesNotDropIt(t *testing.T) {
	w, builder, peer := busyRecord(t)
	w.settle("check", domain.TurnStateFailed)
	w.done(builder, "build")
	w.reader.hold = func() { w.retry(peer, "again", "check") }
	w.remove(builder)
	wholeRecord(t, w.kept(builder))
	if got := w.only(); got.State != domain.SwarmOpen {
		t.Fatalf("the retry was undone: %+v", got)
	}
}

// A sweep can list the records while a copy is still being taken, and read the
// worker after its delete.
func TestASweepThatListsDuringACopyDoesNotReplaceIt(t *testing.T) {
	w, builder, _ := busyRecord(t)
	w.done(builder, "build")
	w.clock = w.clock.Add(time.Minute)
	held, release, copied := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w.reader.hold = func() {
		close(held)
		<-release
	}
	go func() {
		defer close(copied)
		w.svc.CopyBeforeDelete(w.ctx, builder)
	}()
	<-held
	w.reader.during = func() {
		close(release)
		<-copied
		w.drop(builder)
	}
	w.sweep()
	wholeRecord(t, w.kept(builder))
}

// A copy that failed wrote nothing, so a reading in flight is still the best
// there is.
func TestAFailedCopyDoesNotDropAReading(t *testing.T) {
	w, builder, peer := busyRecord(t)
	w.clock = w.clock.Add(time.Minute)
	w.done(peer, "check")
	w.reader.during = func() {
		w.reader.fail[builder] = errors.New("the task status cannot be read")
		w.svc.CopyBeforeDelete(w.ctx, builder)
		delete(w.reader.fail, builder)
	}
	w.sweep()
	if got := w.kept(peer); got.State != domain.SwarmWorkerFinished {
		t.Fatalf("the reading in flight was dropped: %+v", got)
	}
}
