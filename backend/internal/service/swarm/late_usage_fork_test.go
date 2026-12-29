package swarm_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

type timedUsage struct {
	at time.Time
	domain.UsageModelAggregate
}

func (f facts) SwarmUsageBefore(_ context.Context, id domain.SessionID, before time.Time) (rows []domain.UsageModelAggregate, unplaced bool, err error) {
	for _, used := range f.timed[id] {
		if used.at.Before(before) {
			rows = append(rows, used.UsageModelAggregate)
		}
	}
	return rows, len(f.usage[id]) > 0, nil
}

func spent(model string, tokens, nanos int64) domain.UsageModelAggregate {
	none := int64(0)
	return domain.UsageModelAggregate{ModelID: model, Tokens: domain.UsageTokenMetrics{InputTokens: &none, CachedInputTokens: &none, OutputTokens: &tokens},
		Cost: domain.UsageCostAggregate{EventCount: 1, PricedEventCount: 1, PricedTotalNanos: nanos}}
}

func (w *world) used(id domain.SessionID, at time.Time, usage domain.UsageModelAggregate) {
	w.store.timed[id] = append(w.store.timed[id], timedUsage{at, usage})
}

// opened is the worker as someone opening the record sees it.
func (w *world) opened(id domain.SessionID) domain.SwarmWorker {
	w.t.Helper()
	got, err := w.svc.Get(w.ctx, "", "", w.only().ID)
	w.must(err)
	return got.Workers[slices.IndexFunc(got.Workers, func(worker domain.SwarmWorker) bool { return worker.SessionID == id })]
}

func wantUsage(t *testing.T, why string, got *domain.SwarmUsage, tokens int64, cost float64, model string, reasons ...domain.SwarmInexactReason) {
	t.Helper()
	if got == nil || got.OutputTokens == nil || *got.OutputTokens != tokens || got.CostUSD == nil || *got.CostUSD != cost || got.Model != model ||
		!slices.Equal(got.InexactReasons, reasons) || got.Exact != (len(reasons) == 0) {
		t.Fatalf("%s: usage = %+v, want %d tokens, $%v, %s, %v", why, got, tokens, cost, model, reasons)
	}
}

// endedSwarm is a done swarm whose worker had this much usage recorded by then.
func endedSwarm(t *testing.T, saved ...domain.UsageModelAggregate) (w *world, boss, builder domain.SessionID, finished time.Time) {
	t.Helper()
	w, boss, builder = openGoal(t)
	w.work(builder, boss, "build")
	w.run("build")
	w.store.usage[builder] = saved
	finished = w.settle("build", domain.TurnStateCompleted)
	w.finish(boss, builder)
	w.sweepToEnd()
	if got := w.only(); got.State != domain.SwarmDone || got.Workers[0].EndedAt == nil || !got.Workers[0].EndedAt.Equal(finished) {
		t.Fatalf("record = %+v, want it done and the worker finished at %s", got, finished)
	}
	return w, boss, builder, finished
}

// again gives the worker more work once the swarm is over.
func (w *world) again(worker domain.SessionID) (started time.Time) {
	w.t.Helper()
	w.clock = w.clock.Add(time.Minute)
	_, err := w.message(worker, "later", domain.ConversationMessage{})
	w.must(err)
	w.run("later")
	turns, err := w.store.SwarmTurns(w.ctx, []string{"later"})
	w.must(err)
	return *turns["later"].StartedAt
}

func TestUsageRecordedAfterTheSwarmEndedIsCounted(t *testing.T) {
	w, _, builder, finished := endedSwarm(t)
	w.used(builder, finished.Add(-time.Second), spent("model-a", 5, 2e9))
	// The last reply's usage can carry a time after the turn's end.
	w.used(builder, finished.Add(time.Second), spent("model-a", 7, 1e9))
	wantUsage(t, "before any later work", w.opened(builder).Usage, 12, 3, "model-a")

	next := w.again(builder)
	w.used(builder, next, spent("model-b", 100, 50e9))
	wantUsage(t, "after later work", w.opened(builder).Usage, 12, 3, "model-a")

	// Usage with no time could be the later work's.
	w.store.usage[builder] = []domain.UsageModelAggregate{spent("model-c", 1000, 1e9)}
	wantUsage(t, "with usage that has no time", w.opened(builder).Usage, 12, 3, "model-a", domain.SwarmInexactMissingCounts)

	// Deleting the session keeps what was shown, that some is missing too.
	w.remove(builder)
	wantUsage(t, "after the session's delete", w.opened(builder).Usage, 12, 3, "model-a", domain.SwarmInexactMissingCounts)
}

// switched records a switch of the worker's interface that ended in this phase.
func (w *world) switched(worker domain.SessionID, from, to domain.SessionMode, phase domain.SessionInterfaceTransitionPhase, asked, done time.Time) {
	w.t.Helper()
	id := string(from) + "-" + string(to) + "-" + string(phase)
	_, _, err := w.store.CreateSessionInterfaceTransition(w.ctx, domain.SessionInterfaceTransition{
		ID: id, SessionID: worker, SourceMode: from, TargetMode: to, Policy: domain.SessionInterfaceTransitionDrain,
		HistoryPolicy: domain.SessionInterfaceTransitionHistoryStrict, Phase: domain.SessionInterfaceTransitionRequested, CreatedAt: asked, UpdatedAt: asked,
	})
	w.must(err)
	moved, err := w.store.AdvanceSessionInterfaceTransition(w.ctx, id, domain.SessionInterfaceTransitionRequested, phase, "", "", "", done)
	w.must(err)
	if !moved {
		w.t.Fatalf("switch %s did not finish", id)
	}
}

func TestTerminalWorkAfterTheSwarmEndedIsNotCounted(t *testing.T) {
	for name, test := range map[string]struct {
		asked            time.Duration
		imported, undone bool
	}{
		"with no turn to show for it":              {asked: 2 * time.Second},
		"with its turns imported on the way back":  {asked: 2 * time.Second, imported: true},
		"with the switch asked for before the end": {asked: -500 * time.Millisecond},
		// A switch to chat that fails late puts the session back in its terminal.
		"with a switch to chat undone after the end": {asked: -500 * time.Millisecond, undone: true},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, builder, finished := endedSwarm(t, spent("model-a", 5, 2e9))
			w.store.usage[builder] = nil
			w.used(builder, finished.Add(-time.Second), spent("model-a", 5, 2e9))
			w.used(builder, finished.Add(time.Second), spent("model-a", 7, 1e9))
			from, to, phase := domain.SessionModeChat, domain.SessionModeTUI, domain.SessionInterfaceTransitionCompleted
			if test.undone {
				from, to, phase = to, from, domain.SessionInterfaceTransitionFailed
			}
			w.switched(builder, from, to, phase, finished.Add(test.asked), finished.Add(3*time.Second))
			w.used(builder, finished.Add(4*time.Second), spent("model-b", 100, 50e9))
			w.switched(builder, domain.SessionModeTUI, domain.SessionModeChat, domain.SessionInterfaceTransitionCompleted, finished.Add(5*time.Second), finished.Add(6*time.Second))
			if test.imported {
				w.again(builder)
			}
			wantUsage(t, "back in chat", w.opened(builder).Usage, 12, 3, "model-a")
			w.remove(builder)
			wantUsage(t, "after the session's delete", w.opened(builder).Usage, 12, 3, "model-a")
		})
	}
}

func TestASavedCountIsNeverLowered(t *testing.T) {
	w, boss, builder, _ := endedSwarm(t, spent("model-a", 40, 4e9))
	kept := func(why string) {
		t.Helper()
		wantUsage(t, why, w.opened(builder).Usage, 40, 4, "model-a")
	}
	kept("as saved")

	w.store.usage[builder] = nil
	kept("the service has nothing")
	w.used(builder, w.clock, spent("model-a", 3, 1e9))
	kept("the service has less")
	w.used(builder, w.clock, spent("model-a", 90, 1e9))
	w.store.terminal[builder] = true
	kept("the worker is in a terminal now")
	w.store.terminal[builder] = false
	w.reader.fail[boss] = errors.New("the goal cannot be read")
	kept("the goal cannot be read")
	delete(w.reader.fail, boss)
	rec, _, err := w.store.GetSession(w.ctx, builder)
	w.must(err)
	rec.IsTerminated = true
	w.must(w.store.UpdateSession(w.ctx, rec))
	wantUsage(t, "the service has more and the worker's session has ended", w.opened(builder).Usage, 93, 2, "model-a")
}

// A switch to the terminal that failed or was cancelled leaves the worker in its chat.
func TestASwitchToATerminalThatDidNotHappenDoesNotEndTheCount(t *testing.T) {
	for _, phase := range []domain.SessionInterfaceTransitionPhase{domain.SessionInterfaceTransitionFailed, domain.SessionInterfaceTransitionCancelled} {
		w, _, builder, finished := endedSwarm(t)
		w.used(builder, finished.Add(-time.Second), spent("model-a", 5, 2e9))
		w.switched(builder, domain.SessionModeChat, domain.SessionModeTUI, phase, finished.Add(500*time.Millisecond), finished.Add(700*time.Millisecond))
		w.used(builder, finished.Add(time.Second), spent("model-a", 7, 1e9))
		w.used(builder, w.again(builder), spent("model-b", 100, 50e9))
		wantUsage(t, string(phase), w.opened(builder).Usage, 12, 3, "model-a")
	}
}

// A count someone has seen stays, whatever happens to what it was counted from.
func TestACountThatWasShownIsKept(t *testing.T) {
	for name, saved := range map[string][]domain.UsageModelAggregate{"over a saved one": {spent("model-a", 40, 4e9)}, "with none saved": nil} {
		t.Run(name, func(t *testing.T) {
			shown := func(t *testing.T) (w *world, boss, builder domain.SessionID, kept func(why string)) {
				w, boss, builder, finished := endedSwarm(t, saved...)
				w.used(builder, finished.Add(-time.Second), spent("model-a", 12, 1e9))
				tokens, cost := int64(12), 1.0
				if saved != nil {
					tokens, cost = 52, 5
				}
				kept = func(why string) {
					t.Helper()
					wantUsage(t, why, w.opened(builder).Usage, tokens, cost, "model-a")
				}
				kept("opened")
				return w, boss, builder, kept
			}
			t.Run("the orchestrator is deleted", func(t *testing.T) {
				w, boss, builder, kept := shown(t)
				w.remove(boss)
				kept("without the orchestrator")
				w.remove(builder)
				kept("without the worker too")
			})
			t.Run("the worker is moved to a terminal", func(t *testing.T) {
				w, _, builder, kept := shown(t)
				w.store.terminal[builder] = true
				kept("in a terminal")
				w.remove(builder)
				kept("deleted there")
			})
		})
	}
}

type unsaved struct{ facts }

func (unsaved) SaveSwarmWorkers(context.Context, string, []domain.SwarmWorker) error {
	return errors.New("the disk is full")
}

// A count that cannot be saved is not shown, since it could be lower next time.
func TestACountThatCannotBeSavedIsNotShown(t *testing.T) {
	w, _, builder, finished := endedSwarm(t, spent("model-a", 40, 4e9))
	w.used(builder, finished.Add(-time.Second), spent("model-a", 12, 1e9))
	w.svc = swarm.New(swarm.Deps{Store: unsaved{w.store}, Reader: w.reader, Log: slog.New(slog.DiscardHandler)})
	wantUsage(t, "not saved", w.opened(builder).Usage, 40, 4, "model-a")
	w.restart()
	wantUsage(t, "saved", w.opened(builder).Usage, 52, 5, "model-a")
}

// A sweep still reading when the record is opened does not put the old count back.
func TestASweepDoesNotReplaceACountSavedMeanwhile(t *testing.T) {
	w, builder, _ := busyRecord(t)
	w.done(builder, "build")
	w.clock = w.clock.Add(time.Minute)
	w.sweep()
	before := *w.kept(builder).Usage.OutputTokens
	w.used(builder, w.kept(builder).EndedAt.Add(-time.Millisecond), spent("model-a", 12, 1e9))
	w.clock = w.clock.Add(time.Hour) // long enough for a sweep to read it again
	shown := int64(0)
	w.reader.during = func() { shown = *w.opened(builder).Usage.OutputTokens }
	w.sweep()
	if got := *w.kept(builder).Usage.OutputTokens; shown != before+12 || got != shown {
		t.Fatalf("%d tokens were shown and then %d saved, want %d", shown, got, before+12)
	}
}

// The record is the service's own, so who opens it does not limit the count.
func TestTheCountIsNotReadAsWhoOpensTheRecord(t *testing.T) {
	w, _, builder, finished := endedSwarm(t)
	w.used(builder, finished.Add(-time.Second), spent("model-a", 12, 1e9))
	w.reader.caller = nil
	_, err := w.svc.Get(context.WithValue(w.ctx, callerKey{}, "an agent token"), "", "", w.only().ID)
	w.must(err)
	if w.reader.caller != nil {
		t.Fatalf("the count was read as %v", w.reader.caller)
	}
	wantUsage(t, "saved", w.only().Workers[0].Usage, 12, 1, "model-a")
}

// A cost stays until every reply has a price, and then is the whole one.
func TestAKnownCostStaysUntilLateUsageHasItsPrice(t *testing.T) {
	w, _, builder, finished := endedSwarm(t, spent("model-a", 40, 1e9))
	unpriced := spent("model-a", 2, 0)
	unpriced.Cost.PricedEventCount = 0
	w.used(builder, finished.Add(-time.Second), unpriced)
	wantUsage(t, "no price yet", w.opened(builder).Usage, 42, 1, "model-a")
	w.store.timed[builder][0].UsageModelAggregate = spent("model-a", 2, 5e8)
	wantUsage(t, "the price came", w.opened(builder).Usage, 42, 1.5, "model-a")
	w.remove(builder)
	wantUsage(t, "after the session's delete", w.opened(builder).Usage, 42, 1.5, "model-a")
}

// A reply can come without one of its counts, which makes that sum unknown.
func TestALateReplyThatLacksACountKeepsTheKnownOnes(t *testing.T) {
	tokens := func(input, cached, output *int64) domain.UsageModelAggregate {
		usage := spent("model-a", 0, 1e9)
		usage.Tokens = domain.UsageTokenMetrics{InputTokens: input, CachedInputTokens: cached, OutputTokens: output}
		return usage
	}
	count := func(value int64) *int64 { return &value }
	for name, test := range map[string]struct {
		late                  domain.UsageModelAggregate
		input, cached, output int64
	}{
		"the output, and less input than the known output": {tokens(count(10), count(5), nil), 110, 45, 20},
		"the output, and more input":                       {tokens(count(1000), count(5), nil), 1100, 45, 20},
		"the input":                                        {tokens(nil, nil, count(3)), 100, 40, 23},
		"everything":                                       {tokens(nil, nil, nil), 100, 40, 20},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, builder, finished := endedSwarm(t, tokens(count(100), count(40), count(20)))
			w.used(builder, finished.Add(-time.Second), test.late)
			shown := func(why string) {
				t.Helper()
				got := w.opened(builder).Usage
				wantUsage(t, why, got, test.output, 2, "model-a", domain.SwarmInexactMissingCounts)
				if got.InputTokens == nil || *got.InputTokens != test.input || got.CachedInputTokens == nil || *got.CachedInputTokens != test.cached {
					t.Fatalf("%s: usage = %+v, want %d input tokens, %d of them cached", why, got, test.input, test.cached)
				}
			}
			shown("with the late reply")
			w.remove(builder)
			shown("after the session's delete")
		})
	}
}

// A terminal session's status names no turn, so its record has no finish to count from.
func TestAWorkerThatFinishedInATerminalKeepsItsCount(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.store.usage[builder] = []domain.UsageModelAggregate{spent("model-a", 5, 2e9)}
	ended := w.finish(boss, builder)
	w.reader.workers[builder] = status("done", "", builder)
	w.sweepToEnd()

	w.used(builder, ended.Add(time.Second), spent("model-b", 100, 50e9))
	w.switched(builder, domain.SessionModeTUI, domain.SessionModeChat, domain.SessionInterfaceTransitionCompleted, ended.Add(2*time.Second), ended.Add(3*time.Second))
	wantUsage(t, "back in chat", w.opened(builder).Usage, 5, 2, "model-a")
	w.remove(builder)
	wantUsage(t, "after the session's delete", w.opened(builder).Usage, 5, 2, "model-a")
}
