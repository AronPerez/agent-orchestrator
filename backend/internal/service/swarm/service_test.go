package swarm_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type reader struct {
	goals, workers map[domain.SessionID]domain.TaskStatus
	gone           map[domain.SessionID]bool
	reads          int
}

func (r *reader) Goal(_ context.Context, id domain.SessionID, _ string) (domain.TaskStatus, error) {
	r.reads++
	if r.gone[id] {
		return domain.TaskStatus{}, swarm.ErrSessionGone
	}
	return r.goals[id], nil
}

func (r *reader) Worker(_ context.Context, id domain.SessionID) (domain.TaskStatus, error) {
	if r.gone[id] {
		return domain.TaskStatus{}, swarm.ErrSessionGone
	}
	return r.workers[id], nil
}

type facts struct {
	*sqlite.Store
	prs   map[domain.SessionID][]domain.PullRequest
	usage map[domain.SessionID][]domain.UsageModelAggregate
	// tasks are the queued starts of each goal turn.
	tasks     map[string][]domain.BacklogTask
	terminal  map[domain.SessionID]bool
	subagents map[domain.SessionID]int64
}

func (f facts) ListBacklogTasks(_ context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	var out []domain.BacklogTask
	for _, turn := range filter.OriginTurnIDs {
		out = append(out, f.tasks[turn]...)
	}
	return out, nil
}

func (f facts) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	rec, found, err := f.Store.GetSession(ctx, id)
	if f.terminal[id] {
		rec.Mode = domain.SessionModeTUI
	}
	return rec, found, err
}

func (f facts) SwarmSubagentCount(_ context.Context, id domain.SessionID) (int64, error) {
	return f.subagents[id], nil
}

func (f facts) ListPRsBySession(_ context.Context, id domain.SessionID) ([]domain.PullRequest, error) {
	return f.prs[id], nil
}

func (f facts) ListUsageModelAggregates(_ context.Context, id domain.SessionID) ([]domain.UsageModelAggregate, error) {
	return f.usage[id], nil
}

type world struct {
	t      *testing.T
	ctx    context.Context
	store  facts
	reader *reader
	svc    *swarm.Service
	clock  time.Time
	convs  map[domain.SessionID]string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, ctx: context.Background(), clock: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), convs: map[domain.SessionID]string{}}
	w.store = facts{Store: sqlitetest.MustOpen(t), prs: map[domain.SessionID][]domain.PullRequest{}, usage: map[domain.SessionID][]domain.UsageModelAggregate{},
		tasks: map[string][]domain.BacklogTask{}, terminal: map[domain.SessionID]bool{}, subagents: map[domain.SessionID]int64{}}
	w.reader = &reader{goals: map[domain.SessionID]domain.TaskStatus{}, workers: map[domain.SessionID]domain.TaskStatus{}, gone: map[domain.SessionID]bool{}}
	w.restart()
	for _, id := range []string{"shop", "other"} {
		w.must(w.store.UpsertProject(w.ctx, domain.ProjectRecord{ID: id, Path: t.TempDir(), RegisteredAt: w.clock}))
	}
	return w
}

// restart replaces the service, as a new daemon on the same database would.
func (w *world) restart() {
	w.svc = swarm.New(swarm.Deps{Store: w.store, Reader: w.reader, Now: func() time.Time { return w.clock }, Log: slog.New(slog.DiscardHandler)})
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
	at := w.tick()
	rec, err := w.store.CreateSession(w.ctx, domain.SessionRecord{
		ProjectID: domain.ProjectID(project), Kind: kind, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		DisplayName: name, ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: at, UpdatedAt: at,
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
	got, err := w.svc.List(w.ctx, "", filter)
	w.must(err)
	return got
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
	w.sweep()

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
	w.sweep()
	if w.reader.reads != 3 || w.only().State != domain.SwarmDone {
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

func TestASessionReadsOnlyItsOwnProject(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("other", domain.KindWorker, "outsider")
	w.goal(boss, "goal", domain.ConversationMessage{})

	for caller, want := range map[domain.SessionID]int{boss: 1, outsider: 0, "no-such-session": 0} {
		for _, project := range []domain.ProjectID{"", "shop"} {
			got, err := w.svc.List(w.ctx, caller, domain.SwarmFilter{ProjectID: project})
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
