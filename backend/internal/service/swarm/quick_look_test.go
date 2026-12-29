package swarm_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

// within steps the clock the way Run ticks, sweeping until the record matches,
// and fails once limit has passed.
func (w *world) within(limit time.Duration, matches func(domain.Swarm) bool) {
	w.t.Helper()
	start := w.clock
	for {
		w.clock = w.clock.Add(swarm.SweepInterval)
		if w.clock.Sub(start) > limit {
			w.t.Fatalf("not in the record within %s: %+v", limit, w.only())
		}
		w.sweep()
		if matches(w.only()) {
			return
		}
	}
}

// sweepFor sweeps as Run does for this long, calling each before every look.
func (w *world) sweepFor(d time.Duration, each func()) {
	w.t.Helper()
	for end := w.clock.Add(d); w.clock.Before(end); {
		w.clock = w.clock.Add(swarm.SweepInterval)
		if each != nil {
			each()
		}
		w.sweep()
	}
}

// doing records what a session's agent is doing.
func (w *world) doing(id domain.SessionID, state domain.ActivityState) {
	w.t.Helper()
	rec, _, err := w.store.Store.GetSession(w.ctx, id)
	w.must(err)
	rec.Activity = domain.Activity{State: state, LastActivityAt: w.tick()}
	rec.UpdatedAt = rec.Activity.LastActivityAt
	w.must(w.store.UpdateSession(w.ctx, rec))
}

// ask leaves an approval or a question open, as a woken agent does when turn is "".
func (w *world) ask(id domain.SessionID, turn, request string, kind domain.ActivityKind) {
	w.t.Helper()
	if turn != "" {
		turn = "provider-" + turn
	}
	w.must(w.store.UpsertActivity(w.ctx, w.convs[id], turn, domain.ConversationActivity{
		ID: request, Kind: kind, Status: domain.ActivityStatusPending, Summary: "which?", RequestID: request, Detail: []byte(`{}`),
	}, w.tick()))
	w.doing(id, domain.ActivityWaitingInput)
}

// resolve closes a request as an answer or a skip does.
func (w *world) resolve(id domain.SessionID, request string) {
	w.t.Helper()
	w.must(w.store.ResolveApproval(w.ctx, w.convs[id], request, `{}`, w.tick()))
}

// sweepToEnd takes both looks a done reading needs to end a swarm.
func (w *world) sweepToEnd() {
	w.t.Helper()
	w.sweep()
	w.clock = w.clock.Add(swarm.EndConfirm)
	w.sweep()
}

func isDone(s domain.Swarm) bool { return s.State == domain.SwarmDone }

// openGoal is a goal being worked on, with one worker it started.
func openGoal(t *testing.T) (w *world, boss, builder domain.SessionID) {
	t.Helper()
	w = newWorld(t)
	boss = w.session("shop", domain.KindOrchestrator, "boss")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	builder = w.spawn("shop", domain.KindWorker, "builder", boss)
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.reader.workers[builder] = status("running", "build", builder)
	w.sweep()
	return w, boss, builder
}

// finish ends the goal's turn and its worker, as the status reading then says.
// It returns when the turn ended.
func (w *world) finish(boss, builder domain.SessionID) time.Time {
	w.t.Helper()
	w.answer("goal", "all shipped")
	at := w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.reader.workers[builder] = status("done", "build", builder)
	return at
}

func (w *world) stillOpen(why string) {
	w.t.Helper()
	if got := w.only(); got.State != domain.SwarmOpen || got.EndedAt != nil {
		w.t.Fatalf("%s: ended: %+v", why, got)
	}
}

func TestANewWorkerIsRecordedWithinSeconds(t *testing.T) {
	w, boss, builder := openGoal(t)
	tester := w.spawn("shop", domain.KindWorker, "tester", boss)
	w.reader.goals[boss] = status("running", "goal", boss, builder, tester)
	w.reader.workers[tester] = status("running", "test", tester)
	w.within(5*time.Second, func(s domain.Swarm) bool { return len(s.Workers) == 2 })
}

func TestAnEndedGoalIsRecordedWithinSeconds(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.within(6*time.Second, isDone)
	if got := w.only(); got.Result != "all shipped" || got.EndedAt == nil {
		t.Fatalf("done = %+v", got)
	}
}

// Neither a message nor a steer to a worker not listed yet changes a watched fact.
func TestASteeredWorkerIsRecordedWithinAMinute(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	helper := w.session("shop", domain.KindWorker, "helper")
	_, err := w.message(helper, "own", domain.ConversationMessage{})
	w.must(err)
	w.run("own")
	w.goal(boss, "goal", domain.ConversationMessage{})
	w.run("goal")
	w.reader.goals[boss] = status("running", "goal", boss)
	w.sweepFor(10*time.Second, nil)

	w.steer(helper, boss, "own", "nudge", "check the pay button too")
	w.within(time.Minute+swarm.SweepInterval, func(s domain.Swarm) bool { return len(s.Workers) == 1 })
}

func TestAnEndedSwarmWithABusyWorkerIsReadOnceAMinute(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.answer("goal", "all shipped")
	w.settle("goal", domain.TurnStateCompleted)
	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.within(6*time.Second, isDone)

	reads, turn := w.reader.reads, 0
	w.sweepFor(time.Minute, func() {
		turn++
		w.doing(builder, domain.ActivityActive)
		w.doing(builder, []domain.ActivityState{domain.ActivityIdle, domain.ActivityActive}[turn%2])
	})
	if got := w.reader.reads - reads; got > 1 {
		t.Fatalf("reads of an ended swarm in a minute = %d, want at most 1", got)
	}
}

func TestAQuietOpenSwarmIsNotReadEveryTick(t *testing.T) {
	w, _, _ := openGoal(t)
	w.sweepFor(swarm.SweepInterval, nil) // the worker just listed joins the watched sessions
	reads := w.reader.reads
	w.sweepFor(50*time.Second, nil)
	if got := w.reader.reads - reads; got != 0 {
		t.Fatalf("reads with nothing changed = %d, want 0", got)
	}
}

func TestAFailingReadIsNotRetriedEveryTick(t *testing.T) {
	w, boss, _ := openGoal(t)
	w.reader.fail[boss] = errors.New("the session is in a terminal")
	w.doing(boss, domain.ActivityActive)
	w.clock = w.clock.Add(time.Minute)
	if err := w.svc.Sweep(w.ctx); err == nil {
		t.Fatal("the first failing read warns")
	}
	reads, turn := w.reader.reads, 0
	w.sweepFor(50*time.Second, func() {
		turn++
		w.doing(boss, []domain.ActivityState{domain.ActivityIdle, domain.ActivityActive}[turn%2])
	})
	if got := w.reader.reads - reads; got != 0 {
		t.Fatalf("reads of a goal that cannot be read = %d, want 0 within a minute", got)
	}
}

// Between a background task's end and the turn that follows, one reading can
// find nothing left to wait for.
func TestOneDoneReadingDoesNotEndASwarm(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.sweepFor(swarm.SweepInterval, nil)
	w.stillOpen("after one done reading")

	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.doing(boss, domain.ActivityIdle)
	w.sweepFor(10*time.Second, nil)
	w.stillOpen("working again")

	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.doing(boss, domain.ActivityIdle)
	w.sweepFor(swarm.SweepInterval, nil)
	w.stillOpen("after one done reading, again")
	w.within(6*time.Second, isDone)
}

// A chat agent woken by its own background task works with no turn, which the
// status reading does not see.
func TestAnAgentWorkingWithoutATurnHoldsTheEnd(t *testing.T) {
	for name, holding := range map[string]struct {
		state    domain.ActivityState
		ofWorker bool
	}{
		"the orchestrator is working":        {state: domain.ActivityActive},
		"a worker is working":                {state: domain.ActivityActive, ofWorker: true},
		"a woken worker waits on permission": {state: domain.ActivityBlocked, ofWorker: true},
	} {
		t.Run(name, func(t *testing.T) {
			w, boss, builder := openGoal(t)
			agent := boss
			if holding.ofWorker {
				agent = builder
			}
			w.finish(boss, builder)
			w.doing(agent, holding.state)
			w.sweepFor(2*time.Minute, nil)
			w.stillOpen(name)
			if got := w.only(); got.Workers[0].State != domain.SwarmWorkerFinished {
				t.Fatalf("the reading is still recorded: %+v", got.Workers)
			}

			w.doing(agent, domain.ActivityIdle)
			w.within(6*time.Second, isDone)
		})
	}
}

// A woken agent can stop at an approval or a question, and a person may take
// hours to answer it.
func TestAnOpenRequestHoldsTheEndUntilItIsClosed(t *testing.T) {
	approval, question := domain.ActivityKindApproval, domain.ActivityKindUserInput
	for name, tc := range map[string]struct {
		kind       domain.ActivityKind
		ofGoalChat bool
		closed     func(w *world, asker domain.SessionID)
	}{
		"a worker's approval, answered": {kind: approval, closed: func(w *world, asker domain.SessionID) {
			w.resolve(asker, "ask")
			w.doing(asker, domain.ActivityActive)
			w.sweepFor(time.Minute, nil)
			w.stillOpen("at work again after the answer")
			w.doing(asker, domain.ActivityIdle)
		}},
		"a worker's question, skipped": {kind: question, closed: func(w *world, asker domain.SessionID) {
			w.resolve(asker, "ask")
			w.doing(asker, domain.ActivityIdle)
		}},
		"the orchestrator's question, expired": {kind: question, ofGoalChat: true, closed: func(w *world, asker domain.SessionID) {
			w.must(w.store.FailPendingInputs(w.ctx, w.convs[asker], "", w.tick()))
			w.doing(asker, domain.ActivityIdle)
		}},
		"the agent exits": {kind: approval, closed: func(w *world, asker domain.SessionID) { w.doing(asker, domain.ActivityExited) }},
		"a restart loses the question": {kind: question, closed: func(w *world, _ domain.SessionID) {
			w.restart()
			w.lost["ask"] = true
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w, boss, builder := openGoal(t)
			asker := builder
			if tc.ofGoalChat {
				asker = boss
			}
			w.finish(boss, builder)
			w.ask(asker, "", "ask", tc.kind)
			w.sweepFor(10*time.Second, nil)
			w.stillOpen("waiting for an answer")
			w.clock = w.clock.Add(3 * time.Hour)
			w.sweepFor(10*time.Second, nil)
			w.stillOpen("still waiting hours later")

			tc.closed(w, asker)
			w.within(6*time.Second, isDone)
		})
	}
}

// An answer that leads to nothing more ends the record when that is noticed, not
// at the earlier turn's end: the record's feed shows what was asked meanwhile.
func TestARequestAnsweredWithNoMoreWorkEndsTheSwarmThen(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.ask(builder, "", "ask", domain.ActivityKindApproval)
	w.sweepFor(10*time.Second, nil)
	w.clock = w.clock.Add(time.Hour)
	w.sweep()
	w.resolve(builder, "ask")
	answered := w.clock
	w.doing(builder, domain.ActivityIdle)
	w.within(6*time.Second, isDone)
	if got := w.only(); got.EndedAt.Before(answered) || got.EndedAt.After(w.clock) {
		t.Fatalf("ended at %s, want between the answer %s and now %s", got.EndedAt, answered, w.clock)
	}
}

// What a worker does with the answer is the goal's, with a turn or without one.
func TestWorkAfterAnAnswerStaysInTheRecord(t *testing.T) {
	for _, inTurn := range []bool{false, true} {
		t.Run(fmt.Sprintf("in a turn=%v", inTurn), func(t *testing.T) {
			w, boss, builder := openGoal(t)
			w.finish(boss, builder)
			w.ask(builder, "", "ask", domain.ActivityKindUserInput)
			w.sweepFor(10*time.Second, nil)
			w.clock = w.clock.Add(time.Hour)
			w.sweep()

			w.resolve(builder, "ask")
			if inTurn {
				_, err := w.message(builder, "answer", domain.ConversationMessage{})
				w.must(err)
				w.run("answer")
				w.reader.goals[boss] = status("running", "goal", boss, builder)
				w.reader.workers[builder] = status("running", "answer", builder)
			}
			w.doing(builder, domain.ActivityActive)
			w.sweepFor(10*time.Second, nil)
			w.stillOpen("at work on the answer")
			tester := w.spawn("shop", domain.KindWorker, "tester", builder)
			w.reader.workers[tester] = status("done", "test", tester)
			w.report(builder, boss, "late", domain.ReportDone, "built it the way you chose")

			if inTurn {
				w.settle("answer", domain.TurnStateCompleted)
				w.reader.goals[boss] = status("done", "goal", boss, builder)
				w.reader.workers[builder] = status("done", "answer", builder)
			}
			w.doing(builder, domain.ActivityIdle)
			w.within(6*time.Second, isDone)
			if got := w.only(); len(got.Workers) != 2 || got.Workers[1].SessionID != tester {
				t.Fatalf("workers = %+v, want the one started after the answer too", got.Workers)
			}
			if got := lines(w.feed("", 0).Entries); !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, "the way you chose") }) {
				t.Fatalf("feed = %q, want what was said after the answer", got)
			}
		})
	}
}

// A request can close without any watched fact moving.
func TestARequestThatClosesUnseenHoldsTheEndAMinuteAtMost(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.ask(builder, "", "ask", domain.ActivityKindUserInput)
	w.sweepFor(10*time.Second, nil)
	w.stillOpen("waiting for an answer")
	w.lost["ask"] = true
	w.within(time.Minute+6*time.Second, isDone)
}

// The open swarm's feed shows what is said while its end is held, so the end it
// then gets must not leave that out. A restart during the hold changes nothing.
func TestWhatWasSaidWhileTheEndWasHeldStaysInTheFeed(t *testing.T) {
	w, boss, builder := openGoal(t)
	finished := w.finish(boss, builder)
	w.doing(builder, domain.ActivityActive)
	w.sweepFor(10*time.Second, nil)
	w.report(builder, boss, "late", domain.ReportDone, "the late build passed")
	w.restart()
	w.sweepFor(10*time.Second, nil)
	w.stillOpen("still working")
	shown := lines(w.feed("", 0).Entries)

	w.doing(builder, domain.ActivityIdle)
	w.within(6*time.Second, isDone)
	wantLines(t, w.feed("", 0).Entries, shown...)
	if got := w.only(); !got.EndedAt.After(finished) {
		t.Fatalf("ended at %s, want after the turn's end %s", got.EndedAt, finished)
	}
}

// A background task started after such work reads as running with no new turn,
// and may end without waking anyone.
func TestARunningReadingWithNoNewTurnKeepsWhatWasSaid(t *testing.T) {
	w, boss, builder := openGoal(t)
	finished := w.finish(boss, builder)
	w.doing(builder, domain.ActivityActive)
	w.sweepFor(10*time.Second, nil)
	w.report(builder, boss, "late", domain.ReportDone, "the late build passed")
	w.sweepFor(10*time.Second, nil)
	shown := lines(w.feed("", 0).Entries)

	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.doing(builder, domain.ActivityIdle)
	w.sweepFor(10*time.Second, nil)
	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.doing(boss, domain.ActivityIdle)
	w.within(6*time.Second, isDone)
	wantLines(t, w.feed("", 0).Entries, shown...)
	if got := w.only(); !got.EndedAt.After(finished) {
		t.Fatalf("ended at %s, want after the turn's end %s", got.EndedAt, finished)
	}
}

// The turns of work the goal went back to say when it ended, as for any goal.
func TestAGoalThatWentBackToWorkEndsWithItsTurnsAgain(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.doing(builder, domain.ActivityActive)
	w.sweepFor(10*time.Second, nil)

	w.doing(builder, domain.ActivityIdle)
	w.work(boss, builder, "more")
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.sweepFor(10*time.Second, nil)
	finished := w.settle("more", domain.TurnStateCompleted)
	done := status("done", "goal", boss, builder)
	done.Turns = []string{"goal", "more"}
	w.reader.goals[boss] = done
	w.within(6*time.Second, isDone)
	if got := w.only(); !got.EndedAt.Equal(finished) {
		t.Fatalf("ended at %s, want the later turn's end %s", got.EndedAt, finished)
	}
}

// The end of a hold needs two quiet looks too: the turn an agent's work leads to
// may not show yet.
func TestOneQuietLookAfterAHoldDoesNotEndASwarm(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.doing(builder, domain.ActivityActive)
	w.sweepFor(time.Minute, nil)
	for _, state := range []domain.ActivityState{domain.ActivityIdle, domain.ActivityActive, domain.ActivityIdle} {
		w.doing(builder, state)
		w.sweepFor(swarm.SweepInterval, nil)
		w.stillOpen("after one look at " + string(state))
	}

	w.reader.goals[boss] = status("running", "goal", boss, builder)
	w.doing(boss, domain.ActivityIdle)
	w.sweepFor(10*time.Second, nil)
	w.stillOpen("working again")

	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.doing(boss, domain.ActivityIdle)
	w.within(6*time.Second, isDone)
}

func TestWhatDoesNotHoldTheEnd(t *testing.T) {
	for name, arrange := range map[string]func(w *world, boss, builder domain.SessionID){
		"a worker waits for input with no request open": func(w *world, _, builder domain.SessionID) { w.doing(builder, domain.ActivityWaitingInput) },
		"a failed turn that was retried left a request": func(w *world, _, builder domain.SessionID) {
			w.work(builder, "", "build")
			w.ask(builder, "build", "ask", domain.ActivityKindApproval)
			w.settle("build", domain.TurnStateFailed)
			w.retry(builder, "again", "build")
			w.run("again")
			w.settle("again", domain.TurnStateCompleted)
		},
		"nothing can answer a worker's question any more": func(w *world, _, builder domain.SessionID) {
			w.ask(builder, "", "ask", domain.ActivityKindUserInput)
			w.lost["ask"] = true
		},
		"other work in the orchestrator's chat asks": func(w *world, boss, _ domain.SessionID) {
			_, err := w.message(boss, "other", domain.ConversationMessage{})
			w.must(err)
			w.run("other")
			w.ask(boss, "", "ask", domain.ActivityKindUserInput)
		},
		"a worker's agent exited": func(w *world, _, builder domain.SessionID) { w.doing(builder, domain.ActivityExited) },
		"a worker was archived": func(w *world, _, builder domain.SessionID) {
			rec, _, err := w.store.Store.GetSession(w.ctx, builder)
			w.must(err)
			rec.IsTerminated, rec.Activity.State = true, domain.ActivityActive
			w.must(w.store.UpdateSession(w.ctx, rec))
		},
		"the orchestrator is busy with another turn": func(w *world, boss, _ domain.SessionID) {
			_, err := w.message(boss, "other", domain.ConversationMessage{})
			w.must(err)
			w.run("other")
			w.doing(boss, domain.ActivityActive)
		},
		"a terminal session is working": func(w *world, boss, _ domain.SessionID) {
			w.store.terminal[boss] = true
			w.doing(boss, domain.ActivityActive)
		},
		"a reused worker works on its own": func(w *world, boss, _ domain.SessionID) {
			helper := w.session("shop", domain.KindWorker, "helper")
			_, err := w.message(helper, "ask", domain.ConversationMessage{Origin: domain.MessageOriginAutomation, SenderSessionID: string(boss)})
			w.must(err)
			w.run("ask")
			w.settle("ask", domain.TurnStateCompleted)
			w.doing(helper, domain.ActivityActive)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, boss, builder := openGoal(t)
			arrange(w, boss, builder)
			w.finish(boss, builder)
			w.within(6*time.Second, isDone)
		})
	}
}

// Nothing ages a chat session's "active", so a stuck one must not keep a swarm open for good.
func TestTheHoldEndsAfterHalfAnHour(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.doing(builder, domain.ActivityActive)
	w.sweepFor(swarm.SweepInterval, nil)

	w.clock = w.clock.Add(29 * time.Minute)
	w.sweep()
	w.stillOpen("within half an hour")
	w.clock = w.clock.Add(time.Minute + swarm.SweepInterval)
	w.sweep()
	if got := w.only(); !isDone(got) {
		t.Fatalf("after half an hour = %+v", got)
	}
}

func TestFailedAndStoppedGoalsAreNotHeld(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%v", stopped), func(t *testing.T) {
			w, boss, builder := openGoal(t)
			w.doing(builder, domain.ActivityActive)
			state, want := domain.TurnStateFailed, domain.SwarmFailed
			if stopped {
				w.svc.Press(w.ctx, "", boss, swarm.Press{})
				state, want = domain.TurnStateInterrupted, domain.SwarmStopped
			}
			w.settle("goal", state)
			w.reader.goals[boss] = failed("goal", "out of disk", boss, builder)
			w.within(swarm.SweepInterval, func(s domain.Swarm) bool { return s.State == want })
		})
	}
}

// A new daemon keeps nothing in memory: it must look twice again.
func TestARestartDoesNotEndOrStickASwarm(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.finish(boss, builder)
	w.doing(builder, domain.ActivityActive)
	w.sweepFor(10*time.Second, nil)
	w.restart()
	w.sweepFor(10*time.Second, nil)
	w.stillOpen("still working after a restart")

	w.doing(builder, domain.ActivityIdle)
	w.restart()
	w.sweep()
	w.stillOpen("after the first look of a new daemon")
	w.within(6*time.Second, isDone)
}

// Until a chat is attached again its background tasks cannot be listed, so the
// status reading can find a goal done that is still waiting for one.
func TestARestartWithABackgroundTaskKeepsTheSwarmOpen(t *testing.T) {
	w, boss, builder := openGoal(t)
	w.answer("goal", "the tests are running")
	w.settle("goal", domain.TurnStateCompleted)
	w.reader.workers[builder] = status("done", "build", builder)
	w.sweepFor(10*time.Second, nil)

	w.restart()
	w.attaching[boss] = true
	w.reader.goals[boss] = status("done", "goal", boss, builder)
	w.sweepFor(2*time.Minute, nil)
	w.stillOpen("not attached yet")

	// Attached: the task is listed again, and no stored fact has changed.
	w.attaching[boss] = false
	w.reader.goals[boss] = status("running", "goal", boss, builder)
	reads := w.reader.reads
	w.sweepFor(swarm.SweepInterval, nil)
	if w.reader.reads != reads+1 {
		t.Fatalf("reads on attaching = %d, want 1", w.reader.reads-reads)
	}
	w.sweepFor(10*time.Second, nil)
	w.stillOpen("waiting for its background task")
}

func TestARestartWithoutABackgroundTaskEndsTheSwarmSoon(t *testing.T) {
	for _, ofWorker := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker=%v", ofWorker), func(t *testing.T) {
			w, boss, builder := openGoal(t)
			w.sweepFor(swarm.SweepInterval, nil)
			chat := boss
			if ofWorker {
				chat = builder
			}
			finished := w.finish(boss, builder)
			w.restart()
			w.attaching[chat] = true
			w.sweepFor(time.Minute, nil)
			w.stillOpen("not attached yet")

			w.attaching[chat] = false
			w.within(6*time.Second, isDone)
			if got := w.only(); !got.EndedAt.Equal(finished) {
				t.Fatalf("ended at %s, want the turn's end %s", got.EndedAt, finished)
			}
		})
	}
}
