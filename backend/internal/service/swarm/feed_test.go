package swarm_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// say writes a message one session sent into another's chat.
func (w *world) say(from, to domain.SessionID, turn, text string) {
	w.t.Helper()
	_, err := w.message(to, turn, domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(from), Text: text})
	w.must(err)
}

func (w *world) activity(to domain.SessionID, turn, id string, kind domain.ActivityKind, status domain.ActivityStatus, summary, requestID string, detail map[string]any) {
	w.t.Helper()
	raw, err := json.Marshal(detail)
	w.must(err)
	w.must(w.store.UpsertActivity(w.ctx, w.convs[to], "provider-"+turn, domain.ConversationActivity{
		ID: id, Kind: kind, Status: status, Summary: summary, RequestID: requestID, Detail: raw,
	}, w.tick()))
}

func (w *world) report(from, target domain.SessionID, id string, state domain.ReportState, note string) {
	w.t.Helper()
	at := w.tick()
	rec, found, err := w.store.GetSession(w.ctx, from)
	w.must(err)
	if !found {
		w.t.Fatalf("no session %s", from)
	}
	report := domain.ReportRecord{ID: id, SessionID: from, ProjectID: rec.ProjectID, TargetSessionID: target, State: state, Note: note,
		CreatedAt: at, DeliveryState: domain.ReportPending, AvailableAt: at, RepeatCount: 1}
	if state == domain.ReportDone {
		report.SettlementDeadline = at
	}
	_, err = w.store.CreateReport(w.ctx, report)
	w.must(err)
}

func (w *world) feed(cursor string, limit int64) domain.SwarmFeed {
	w.t.Helper()
	got, err := w.svc.Feed(w.ctx, "", "shop", w.only().ID, cursor, limit)
	w.must(err)
	return got
}

// lines renders entries oldest first as "kind from>to text".
func lines(entries []domain.SwarmFeedEntry) []string {
	out := []string{}
	for _, e := range slices.Backward(entries) {
		to := ""
		if e.To != nil {
			to = e.To.Name
		}
		line := fmt.Sprintf("%s %s>%s %s", e.Kind, e.From.Name, to, e.Text)
		if e.State != "" {
			line += " [" + e.State + "]"
		}
		if e.MayBeOtherWork {
			line += " (other work?)"
		}
		out = append(out, line)
	}
	return out
}

func wantLines(t *testing.T, entries []domain.SwarmFeedEntry, want ...string) {
	t.Helper()
	if got := lines(entries); !slices.Equal(got, want) {
		t.Fatalf("feed =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// swarmOf records a goal to boss whose sweep finds the given workers.
func (w *world) swarmOf(boss domain.SessionID, workers ...domain.SessionID) {
	w.t.Helper()
	w.reader.goals[boss] = status("running", "goal", append([]domain.SessionID{boss}, workers...)...)
	for _, worker := range workers {
		w.reader.workers[worker] = status("running", "of-"+string(worker), worker)
	}
	w.sweep()
}

func TestASwarmFeedShowsWhatItsSessionsSaidToEachOther(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	outsider := w.session("shop", domain.KindWorker, "outsider")
	foreign := w.session("other", domain.KindWorker, "elsewhere")

	_, err := w.message(builder, "brief", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss),
		ClientMessageID: domain.SessionBriefClientIDPrefix + "builder", Text: "Build the pay button."})
	w.must(err)
	w.run("brief")
	w.say(builder, boss, "back", strings.Repeat("é", 601))
	w.say(builder, outsider, "out", "to someone else")
	w.say(outsider, builder, "in", "from someone else")
	w.say(builder, foreign, "away", "into another project")
	w.activity(builder, "brief", "steer-1", domain.ActivityKindSystem, domain.ActivityStatusCompleted, "steer", "",
		map[string]any{"event": "steer", "text": "Use the blue one.", "senderSessionId": boss, "senderDisplayName": "boss"})
	w.activity(builder, "brief", "steer-own", domain.ActivityKindSystem, domain.ActivityStatusCompleted, "steer", "",
		map[string]any{"event": "steer", "text": "typed by the person"})
	w.activity(builder, "brief", "ask-1", domain.ActivityKindApproval, domain.ActivityStatusPending, "Run the migration?", "req-1", nil)
	w.activity(builder, "brief", "card", domain.ActivityKindUserInput, domain.ActivityStatusPending, "a ledger call", "ao-decision:1", nil)
	w.report(builder, "", "rpt_waiting", domain.ReportSilent, "Orchestrator's own note")
	w.report(builder, "", "rpt_contract_1", domain.ReportStuck, "Orchestrator's own alert")
	w.report(builder, "", "rpt_half", domain.ReportCheckpoint, "half way")
	w.report(builder, boss, "rpt_done", domain.ReportDone, "Button is in.")
	w.report(outsider, boss, "rpt_outsider", domain.ReportDone, "not of this swarm")
	w.swarmOf(boss, builder)

	got := w.feed("", 0)
	// The builder was also sent a message from outside, so its entries are marked.
	wantLines(t, got.Entries,
		"assignment boss>builder Build the pay button. (other work?)",
		"message builder>boss "+strings.Repeat("é", 600)+" (other work?)",
		"message boss>builder Use the blue one. (other work?)",
		"question builder> Run the migration? [pending] (other work?)",
		"report builder> half way [checkpoint] (other work?)",
		"report builder>boss Button is in. [done] (other work?)",
	)
	report, question, steer, long := got.Entries[0], got.Entries[2], got.Entries[3], got.Entries[4]
	if report.ID != "report:rpt_done" || report.Chat != nil || report.Truncated {
		t.Errorf("report = %+v", report)
	}
	if question.ID != "question:ask-1" || question.Chat == nil || question.Chat.SessionID != builder || question.Chat.Sequence == 0 {
		t.Errorf("question = %+v", question)
	}
	if steer.ID != "steer:steer-1" || !long.Truncated || long.Chat == nil || long.Chat.SessionID != boss {
		t.Errorf("steer = %+v, long = %+v", steer, long)
	}
	if got.NextCursor != "" || len(got.Gaps.DeletedSessions) != 0 || got.Gaps.ReportsMayBeMissing {
		t.Errorf("next = %q, gaps = %+v", got.NextCursor, got.Gaps)
	}
}

func TestASwarmFeedKeepsToItsTimeAndDropsWhatWasUndone(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	early := w.session("shop", domain.KindWorker, "early")
	w.say(early, boss, "before", "before the goal")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	w.clock = w.only().RequestedAt.Add(-time.Second)
	w.say(boss, builder, "first", "with the goal")
	w.clock = w.only().RequestedAt.Add(time.Minute)
	w.say(boss, builder, "kept", "kept")
	w.run("kept")
	w.settle("kept", domain.TurnStateCompleted)
	w.say(boss, builder, "undone", "undone")
	w.run("undone")
	w.settle("undone", domain.TurnStateCompleted)
	_, err := w.store.RollbackTurns(w.ctx, w.convs[builder], "undone", w.tick())
	w.must(err)
	w.swarmOf(boss, builder)

	ended := w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.reader.workers[builder] = status("done", "kept", builder)
	w.sweepToEnd()
	if got := w.only(); got.EndedAt == nil || !got.EndedAt.Equal(ended) {
		t.Fatalf("the swarm did not end with its goal: %+v", got)
	}
	w.clock = ended.Add(-time.Second)
	w.say(builder, boss, "last", "as it ended")
	w.say(builder, boss, "after", "after it ended")

	wantLines(t, w.feed("", 0).Entries,
		"message boss>builder with the goal",
		"message boss>builder kept",
		"message builder>boss as it ended",
	)
}

func TestASwarmFeedPagesEqualTimesWithoutLossOrRepeat(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	w.say(boss, builder, "a", "a")
	w.run("a")
	w.say(builder, boss, "b", "b")
	at := w.clock
	w.clock = at.Add(-time.Second)
	w.report(builder, boss, "rpt_same", domain.ReportCheckpoint, "same time as b")
	w.clock = at.Add(-time.Second)
	w.activity(builder, "a", "ask", domain.ActivityKindApproval, domain.ActivityStatusPending, "same time too", "req", nil)
	w.say(boss, builder, "c", "c")
	w.swarmOf(boss, builder)

	want := w.feed("", 0).Entries
	if len(want) != 5 {
		t.Fatalf("feed = %q", lines(want))
	}
	for limit := int64(1); limit <= 5; limit++ {
		var got []domain.SwarmFeedEntry
		cursor := ""
		for range 6 {
			page := w.feed(cursor, limit)
			got = append(got, page.Entries...)
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		if !slices.Equal(lines(got), lines(want)) {
			t.Fatalf("pages of %d = %q, want %q", limit, lines(got), lines(want))
		}
	}
	if _, err := w.svc.Feed(w.ctx, "", "shop", w.only().ID, "not a cursor", 0); code(err) != "INVALID_SWARM_CURSOR" {
		t.Fatalf("bad cursor = %v", err)
	}
}

func TestASwarmFeedMarksOtherWorkAndSaysWhatIsGone(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	next := w.session("shop", domain.KindOrchestrator, "next boss")
	peer := w.session("shop", domain.KindWorker, "peer")
	lead := w.session("shop", domain.KindWorker, "lead")
	w.goal(boss, "goal", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(lead), SenderDisplayName: "lead"})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	w.say(boss, peer, "ask-peer", "can you help")
	w.report(peer, boss, "rpt_peer", domain.ReportDone, "helped")
	w.report(peer, lead, "rpt_peer_lead", domain.ReportDone, "told the asker")
	w.report(peer, next, "rpt_peer_elsewhere", domain.ReportDone, "not yet a member")
	w.report(builder, "", "rpt_builder", domain.ReportCheckpoint, "half way")
	w.report(lead, boss, "rpt_lead", domain.ReportDone, "the asker's own report")
	// peer is not among the started sessions: the send alone makes it a reused worker.
	w.swarmOf(boss, builder)

	wantLines(t, w.feed("", 0).Entries,
		"message lead>boss do goal (other work?)",
		"message boss>peer can you help (other work?)",
		"report peer>boss helped [done] (other work?)",
		"report peer>lead told the asker [done] (other work?)",
		"report builder> half way [checkpoint]",
	)

	// The goal moves to another orchestrator, which makes its holder a member.
	w.settle("goal", domain.TurnStateFailed)
	_, err := w.store.AppendRetryUserMessage(w.ctx, w.convs[boss], next, "generation",
		domain.ConversationMessage{ID: "message-again", ClientMessageID: "again", Role: domain.MessageRoleUser, Origin: domain.MessageOriginDaemon, Text: "do goal"},
		"again", "goal", w.tick())
	w.must(err)
	if got := lines(w.feed("", 0).Entries); !slices.Contains(got, "report peer>next boss not yet a member [done] (other work?)") {
		t.Fatalf("the later holder's traffic is missing: %q", got)
	}

	rec, _, err := w.store.GetSession(w.ctx, builder)
	w.must(err)
	rec.IsTerminated = true
	w.must(w.store.UpdateSession(w.ctx, rec))
	deleted, err := w.store.DeleteTerminatedSession(w.ctx, builder)
	w.must(err)
	if !deleted {
		t.Fatal("the session was not deleted")
	}
	w.clock = w.clock.Add(61 * 24 * time.Hour)
	gaps := w.feed("", 0).Gaps
	if !slices.Equal(gaps.DeletedSessions, []domain.SessionID{builder}) || !gaps.ReportsMayBeMissing {
		t.Fatalf("gaps = %+v", gaps)
	}
}

func TestOneSwarmsFeedIsReadOnlyByItsProject(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("other", domain.KindWorker, "outsider")
	w.goal(boss, "goal", domain.ConversationMessage{})
	id := w.only().ID

	for _, tc := range []struct {
		caller  domain.SessionID
		project domain.ProjectID
	}{{project: "other"}, {caller: outsider, project: "shop"}} {
		if _, err := w.svc.Feed(w.ctx, tc.caller, tc.project, id, "", 0); code(err) != "SWARM_NOT_FOUND" {
			t.Errorf("%+v = %v", tc, err)
		}
	}
	if got, err := w.svc.Feed(w.ctx, boss, "other", id, "", 0); err != nil || len(got.Entries) != 0 {
		t.Errorf("own project = %+v, %v", got, err)
	}
}

func TestASwarmFeedMarksAStartedWorkerGivenOtherWork(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("shop", domain.KindOrchestrator, "outsider")
	lead := w.session("shop", domain.KindWorker, "lead")
	w.goal(boss, "goal", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(lead), SenderDisplayName: "lead"})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	tester := w.spawn("shop", domain.KindWorker, "tester", boss)
	writer := w.spawn("shop", domain.KindWorker, "writer", boss)
	w.say(boss, builder, "build", "build it")
	w.say(boss, writer, "write", "write it")
	w.say(boss, tester, "test", "test it")
	_, err := w.message(tester, "typed", domain.ConversationMessage{Text: "typed by the person"})
	w.must(err)
	w.say(boss, tester, "more", "and this")
	// The orchestrator has other work too, and stays unmarked.
	w.say(outsider, boss, "elsewhere", "about something else")
	w.say(outsider, builder, "extra", "one more thing")
	// The totals count the asker's own message to a started worker as other work.
	w.say(lead, writer, "aside", "while you are at it")
	w.report(builder, "", "rpt_builder", domain.ReportCheckpoint, "half way")
	w.report(tester, "", "rpt_tester", domain.ReportCheckpoint, "testing")
	w.swarmOf(boss, builder, tester, writer)

	wantLines(t, w.feed("", 0).Entries,
		"message lead>boss do goal (other work?)",
		"message boss>builder build it (other work?)",
		"message boss>writer write it (other work?)",
		"message boss>tester test it",
		"message boss>tester and this",
		"message lead>writer while you are at it (other work?)",
		"report builder> half way [checkpoint] (other work?)",
		"report tester> testing [checkpoint]",
	)

	// Work given after the swarm ended cannot be what its entries were about.
	w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss, builder, tester, writer)
	w.reader.workers[builder] = status("done", "build", builder)
	w.reader.workers[tester] = status("done", "more", tester)
	w.reader.workers[writer] = status("done", "aside", writer)
	w.sweepToEnd()
	if w.only().EndedAt == nil {
		t.Fatal("the swarm did not end")
	}
	w.say(outsider, tester, "later", "afterwards")
	if got := lines(w.feed("", 0).Entries); !slices.Contains(got, "report tester> testing [checkpoint]") {
		t.Fatalf("work given after the end marked the worker: %q", got)
	}
}

// steer puts a message into a worker's running turn, from a session or a person.
func (w *world) steer(to, from domain.SessionID, turn, id, text string) {
	w.t.Helper()
	detail := map[string]any{"event": "steer", "text": text}
	if from != "" {
		detail["senderSessionId"] = from
	}
	w.activity(to, turn, id, domain.ActivityKindSystem, domain.ActivityStatusCompleted, "steer", "", detail)
}

func TestATaskSteeredIntoAWorkerIsOtherWork(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	outsider := w.session("shop", domain.KindOrchestrator, "outsider")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	tester := w.spawn("shop", domain.KindWorker, "tester", boss)
	n := int64(5)
	for _, worker := range []domain.SessionID{builder, tester} {
		w.store.usage[worker] = []domain.UsageModelAggregate{{ModelID: "model-a", Tokens: domain.UsageTokenMetrics{InputTokens: &n, CachedInputTokens: &n, OutputTokens: &n}}}
	}
	w.say(boss, builder, "build", "build it")
	w.run("build")
	w.say(boss, tester, "test", "test it")
	w.run("test")
	w.steer(builder, outsider, "build", "from-outside", "and this too")
	w.steer(tester, boss, "test", "from-boss", "the blue one")
	w.steer(tester, "", "test", "from-person", "typed by the person")
	w.swarmOf(boss, builder, tester)

	wantLines(t, w.feed("", 0).Entries,
		"message boss>builder build it (other work?)",
		"message boss>tester test it",
		"message boss>tester the blue one",
	)
	for _, worker := range w.only().Workers {
		var want []domain.SwarmInexactReason
		if worker.SessionID == builder {
			want = []domain.SwarmInexactReason{domain.SwarmInexactOtherWork}
		}
		if worker.Usage == nil || !slices.Equal(worker.Usage.InexactReasons, want) {
			t.Errorf("%s totals = %+v, want reasons %v", worker.Name, worker.Usage, want)
		}
	}
}

func TestTheOrchestratorsOwnAsksOutsideItsGoalAreMarked(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder := w.spawn("shop", domain.KindWorker, "builder", boss)
	w.say(boss, builder, "build", "build it")
	ask := func(turn, text string) {
		w.activity(boss, turn, "ask-"+turn, domain.ActivityKindApproval, domain.ActivityStatusPending, text, "req-"+turn, nil)
	}
	ask("goal", "in the goal?")
	w.report(boss, "", "rpt_goal", domain.ReportCheckpoint, "planning")
	w.swarmOf(boss, builder)
	w.settle("goal", domain.TurnStateFailed)
	_, err := w.store.AppendRetryUserMessage(w.ctx, w.convs[boss], boss, "generation",
		domain.ConversationMessage{ID: "message-again", ClientMessageID: "again", Role: domain.MessageRoleUser, Origin: domain.MessageOriginDaemon, Text: "do goal"},
		"again", "goal", w.tick())
	w.must(err)
	w.run("again")
	ask("again", "in the retry?")
	w.settle("again", domain.TurnStateCompleted)
	_, err = w.message(boss, "second", domain.ConversationMessage{Text: "a second goal"})
	w.must(err)
	w.run("second")
	ask("second", "about the second goal?")
	w.report(boss, "", "rpt_second", domain.ReportCheckpoint, "on the second")
	w.report(builder, boss, "rpt_back", domain.ReportDone, "built")

	want := []string{
		"message boss>builder build it",
		"question boss> in the goal? [pending]",
		"report boss> planning [checkpoint]",
		"question boss> in the retry? [pending]",
		"question boss> about the second goal? [pending] (other work?)",
		"report boss> on the second [checkpoint] (other work?)",
		"report builder>boss built [done]",
	}
	wantLines(t, w.feed("", 0).Entries, want...)

	// A switch to terminal mode ends the live status; the stored turns still answer.
	w.store.terminal[boss] = true
	w.reader.fail[boss] = errors.New("SESSION_MODE_MISMATCH")
	wantLines(t, w.feed("", 0).Entries, want...)
}
