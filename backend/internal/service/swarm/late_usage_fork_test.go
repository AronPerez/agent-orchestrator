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

// serve has the service read from store.
func (w *world) serve(store swarm.Store) {
	w.svc = swarm.New(swarm.Deps{Store: store, Reader: w.reader, Now: func() time.Time { return w.clock }, Log: slog.New(slog.DiscardHandler)})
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
func (w *world) switched(worker domain.SessionID, from, to domain.SessionMode, phase domain.SessionInterfaceTransitionPhase, asked, done time.Time) string {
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
	return id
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

func TestOnlyAnInterruptedSwitchThatEndsTheCountMakesItPartial(t *testing.T) {
	for _, phase := range []domain.SessionInterfaceTransitionPhase{domain.SessionInterfaceTransitionFailed, domain.SessionInterfaceTransitionRecovery} {
		t.Run(string(phase), func(t *testing.T) {
			w, _, builder, finished := endedSwarm(t)
			w.used(builder, finished.Add(-time.Second), spent("model-a", 5, 2e9))
			active := domain.SessionInterfaceTransitionSourceStopped
			id := w.switched(builder, domain.SessionModeChat, domain.SessionModeTUI, active, finished.Add(500*time.Millisecond), finished.Add(700*time.Millisecond))
			wantUsage(t, "in progress", w.opened(builder).Usage, 5, 2, "model-a")

			moved, err := w.store.AdvanceSessionInterfaceTransition(w.ctx, id, active, phase, "", "", "", finished.Add(2*time.Second))
			w.must(err)
			if !moved {
				t.Fatal("switch did not settle")
			}
			var reasons []domain.SwarmInexactReason
			if phase == domain.SessionInterfaceTransitionRecovery {
				w.used(builder, finished.Add(time.Second), spent("model-a", 7, 1e9))
				reasons = []domain.SwarmInexactReason{domain.SwarmInexactMissingCounts}
			}
			w.restart()
			wantUsage(t, "after restart", w.opened(builder).Usage, 5, 2, "model-a", reasons...)
			wantUsage(t, "saved", w.kept(builder).Usage, 5, 2, "model-a", reasons...)
		})
	}

	w, _, builder, finished := endedSwarm(t)
	w.used(builder, finished.Add(time.Second), spent("model-a", 12, 3e9))
	next := w.again(builder)
	w.switched(builder, domain.SessionModeChat, domain.SessionModeTUI, domain.SessionInterfaceTransitionRecovery, next.Add(time.Second), next.Add(2*time.Second))
	wantUsage(t, "earlier turn", w.opened(builder).Usage, 12, 3, "model-a")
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

// databaseUsage reads usage from the database instead of the test's own.
type databaseUsage struct{ facts }

func (d databaseUsage) ListUsageModelAggregates(ctx context.Context, id domain.SessionID) ([]domain.UsageModelAggregate, error) {
	return d.Store.ListUsageModelAggregates(ctx, id)
}

func (d databaseUsage) SwarmUsageBefore(ctx context.Context, id domain.SessionID, before time.Time) ([]domain.UsageModelAggregate, bool, error) {
	return d.Store.SwarmUsageBefore(ctx, id, before)
}

// Later work can leave a reply out that was counted before it: one with no time, or
// one from Goose in the second that work began.
func TestNoShownCountDropsWhenAnotherRises(t *testing.T) {
	begins := time.Date(2026, 1, 2, 4, 0, 0, 200_000_000, time.UTC)
	for name, test := range map[string]struct {
		harness    domain.AgentHarness
		kind       domain.UsageSourceKind
		shown      time.Time
		lateOutput *int64
		wantOutput int64
	}{
		"Goose, in the second later work began": {domain.HarnessGoose, domain.UsageSourceGooseLedger, begins.Truncate(time.Second), new(int64(10)), 500},
		"a reply with no time":                  {domain.HarnessClaudeCode, domain.UsageSourceClaudeMain, time.Time{}, new(int64(10)), 500},
		"Goose, both counts rise":               {domain.HarnessGoose, domain.UsageSourceGooseLedger, begins.Truncate(time.Second), new(int64(600)), 600},
		"no time, output missing":               {domain.HarnessClaudeCode, domain.UsageSourceClaudeMain, time.Time{}, nil, 500},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, builder, finished := endedSwarm(t)
			w.serve(databaseUsage{w.store})
			binding, err := w.store.UpsertUsageBinding(w.ctx, domain.UsageBindingRecord{SessionID: builder, Harness: test.harness, NativeRootID: "root", State: domain.UsageBindingActive, UpdatedAt: finished})
			w.must(err)
			source, err := w.store.InsertUsageSource(w.ctx, domain.UsageSourceRecord{BindingID: binding.ID, Kind: test.kind, NativeSessionID: "native", ArtifactPath: "/tmp/usage", FileIdentity: "one", State: domain.UsageSourcePending, UpdatedAt: finished})
			w.must(err)
			offset := int64(0)
			replied := func(model string, at time.Time, input int64, output *int64, nanos int64) {
				t.Helper()
				none := int64(0)
				w.must(w.store.ApplyUsageChunk(w.ctx, source.ID, offset, finished, domain.SourceCursorState{ByteOffset: offset + 1, State: domain.UsageSourceActive, UpdatedAt: finished}, []domain.ModelUsageEvent{{
					ProviderID: domain.UsageProviderAnthropic, ModelID: model, MeasurementKind: domain.UsageMeasurementNativeReported, SourceEventKey: model, CreatedAt: at,
					Tokens: domain.UsageTokenMetrics{InputTokens: &input, CachedInputTokens: &none, UncachedInputTokens: &input, OutputTokens: output},
					Costs:  domain.UsageEventCosts{EstimatedCostNanos: &nanos, PricingVersion: "test"},
				}}))
				offset++
			}
			shows := func(why string, input, output int64, cost float64, model string, reasons ...domain.SwarmInexactReason) {
				t.Helper()
				got := w.opened(builder).Usage
				wantUsage(t, why, got, output, cost, model, reasons...)
				if got.InputTokens == nil || *got.InputTokens != input {
					t.Fatalf("%s: usage = %+v, want %d input tokens", why, got, input)
				}
			}
			replied("model-a", test.shown, 10, new(int64(500)), 2e9)
			shows("before later work", 10, 500, 2, "model-a")

			w.clock = begins.Add(-time.Minute - 2*time.Second)
			if next := w.again(builder); !next.Equal(begins) {
				t.Fatalf("later work began at %s, want %s", next, begins)
			}
			shows("once later work began", 10, 500, 2, "model-a", domain.SwarmInexactMissingCounts)
			replied("model-b", finished.Add(-time.Second), 5000, test.lateOutput, 1e9)
			shows("with a late reply", 5000, test.wantOutput, 2, "model-a, model-b", domain.SwarmInexactMissingCounts)
			w.remove(builder)
			shows("after the session's delete", 5000, test.wantOutput, 2, "model-a, model-b", domain.SwarmInexactMissingCounts)
		})
	}
}

// A count put together from two readings is not exact, though each one was.
func TestACountFromTwoReadingsIsPartial(t *testing.T) {
	used := func(input, output, nanos int64) domain.UsageModelAggregate {
		usage := spent("model-a", output, nanos)
		usage.Tokens.InputTokens = &input
		return usage
	}
	w, _, builder, finished := endedSwarm(t, used(10, 500, 2e9))
	w.store.usage[builder] = nil
	w.used(builder, finished.Add(-time.Second), used(5000, 10, 1e9))
	for range 2 {
		got := w.opened(builder).Usage
		wantUsage(t, "more input and less output", got, 500, 2, "model-a", domain.SwarmInexactMissingCounts)
		if *got.InputTokens != 5000 {
			t.Fatalf("usage = %+v, want 5000 input tokens", got)
		}
	}
}

// databaseSubagents counts the subagents the database has, not the test's own number.
type databaseSubagents struct{ facts }

func (d databaseSubagents) SwarmSubagentCount(ctx context.Context, id domain.SessionID, before time.Time) (int64, error) {
	return d.Store.SwarmSubagentCount(ctx, id, before)
}

func TestSubagentsOfLaterWorkDoNotMakeTheCountPartial(t *testing.T) {
	partial := []domain.SwarmInexactReason{domain.SwarmInexactSubagents}
	for name, test := range map[string]struct {
		started func(finished, next time.Time) time.Time
		reasons []domain.SwarmInexactReason
	}{
		"started before the finish":     {func(finished, _ time.Time) time.Time { return finished.Add(-time.Second) }, partial},
		"started before the later work": {func(_, next time.Time) time.Time { return next.Add(-time.Second) }, partial},
		"started by the later work":     {func(_, next time.Time) time.Time { return next.Add(time.Second) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, builder, finished := endedSwarm(t)
			w.serve(databaseSubagents{w.store})
			w.clock = test.started(finished, w.again(builder)).Add(-time.Second)
			helper := w.spawn("shop", domain.KindSubagent, "helper", builder)
			w.used(builder, finished.Add(-time.Second), spent("model-a", 5, 2e9))
			wantUsage(t, "with the subagent", w.opened(builder).Usage, 5, 2, "model-a", test.reasons...)
			w.drop(helper)
			w.used(builder, finished.Add(-time.Second), spent("model-a", 7, 1e9))
			wantUsage(t, "once it was deleted", w.opened(builder).Usage, 12, 3, "model-a", test.reasons...)
		})
	}
}

func TestSubagentDeletedBeforeFirstUsageRead(t *testing.T) {
	for name, test := range map[string]struct {
		offset  time.Duration
		reasons []domain.SwarmInexactReason
	}{
		"before later work": {-time.Millisecond, []domain.SwarmInexactReason{domain.SwarmInexactSubagents}},
		"at later work":     {},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, builder, finished := endedSwarm(t)
			w.serve(databaseSubagents{w.store})
			w.clock = w.again(builder).Add(test.offset - time.Second)
			helper := w.spawn("shop", domain.KindSubagent, "helper", builder)
			w.remove(helper)
			w.used(builder, finished.Add(-time.Second), spent("model-a", 5, 2e9))
			wantUsage(t, "first read after deletion", w.opened(builder).Usage, 5, 2, "model-a", test.reasons...)
			w.used(builder, finished.Add(-time.Second), spent("model-a", 7, 1e9))
			wantUsage(t, "late usage", w.opened(builder).Usage, 12, 3, "model-a", test.reasons...)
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
