package swarm_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A goal sent into the running turn has no turn of its own to run: its record
// follows the turn that took it, from when that turn took it.
func TestAGoalSentNowIsRecordedFromWhenTheTurnTookIt(t *testing.T) {
	w := newWorld(t)
	boss := w.session("shop", domain.KindOrchestrator, "boss")
	earlier := w.session("shop", domain.KindWorker, "earlier")
	later := w.session("shop", domain.KindWorker, "later")
	for _, worker := range []domain.SessionID{earlier, later} {
		w.work(worker, boss, "own-"+string(worker))
	}
	w.goal(boss, "first", domain.ConversationMessage{})
	w.run("first")
	w.goal(boss, "goal", domain.ConversationMessage{})
	refused := func(id string) domain.BacklogTask {
		return domain.BacklogTask{ID: domain.BacklogTaskID(id), Name: id, Harness: domain.HarnessCodex, Status: domain.BacklogFailed, CreatedAt: w.tick()}
	}

	w.say(boss, earlier, "for-first", "more of the first goal")
	before := refused("refused-before")

	_, err := w.store.ReserveQueuedTurnForPromotion(w.ctx, w.convs[boss], "goal", w.tick())
	w.must(err)
	note, err := json.Marshal(map[string]any{"event": "steer", "sourceTurnId": "goal"})
	w.must(err)
	w.must(w.store.CompleteQueuedTurnPromotion(w.ctx, w.convs[boss], "goal", "provider-first", domain.ConversationActivity{
		ID: "sent-now", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted, Detail: note,
	}, w.tick()))

	w.say(boss, later, "for-goal", "part of the goal")
	w.store.tasks["first"] = []domain.BacklogTask{before, refused("refused-after")}
	goal := func() domain.Swarm {
		all := w.swarms(domain.SwarmFilter{})
		return all[slices.IndexFunc(all, func(s domain.Swarm) bool { return s.TurnID == "goal" })]
	}
	names := func(s domain.Swarm) (out []string) {
		for _, worker := range s.Workers {
			out = append(out, worker.Name)
		}
		slices.Sort(out)
		return out
	}

	w.reader.goals[boss] = status("running", "first", boss)
	w.sweep()
	if got := goal(); got.State != domain.SwarmOpen || !slices.Equal(names(got), []string{"later", "refused-after"}) {
		t.Fatalf("while the turn runs: state = %s, workers = %q", got.State, names(got))
	}

	// The earlier goal owns the turn, so its record keeps everything in it,
	// what was done for the goal sent into it included.
	first := func() domain.Swarm {
		all := w.swarms(domain.SwarmFilter{})
		return all[slices.IndexFunc(all, func(s domain.Swarm) bool { return s.TurnID == "first" })]
	}
	if got, want := names(first()), []string{"earlier", "later", "refused-after", "refused-before"}; !slices.Equal(got, want) {
		t.Fatalf("earlier goal's workers = %q, want %q", got, want)
	}

	ended := w.settle("first", domain.TurnStateCompleted)
	// The turn is older than the goal, so the orchestrator going idle is what
	// gets the record read again.
	w.doing(boss, domain.ActivityIdle)
	w.reader.goals[boss] = status("done", "first", boss)
	w.sweepToEnd()
	if got := goal(); got.State != domain.SwarmDone || got.EndedAt == nil || !got.EndedAt.Equal(ended) {
		t.Fatalf("after the turn ended: %+v, want done at %v", got, ended)
	}
}

// A question asked before the turn took the goal in is the earlier goal's, so
// only that goal's record waits for the answer.
func TestOnlyAQuestionAskedAfterTheGoalWasTakenInHoldsItsRecord(t *testing.T) {
	sentNow := func(w *world, boss domain.SessionID) {
		_, err := w.store.ReserveQueuedTurnForPromotion(w.ctx, w.convs[boss], "goal", w.tick())
		w.must(err)
		w.must(w.store.CompleteQueuedTurnPromotion(w.ctx, w.convs[boss], "goal", "provider-first", domain.ConversationActivity{
			ID: "steer", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted, Detail: []byte(`{}`),
		}, w.tick()))
	}
	inABatch := func(w *world, boss domain.SessionID) {
		batch, err := w.store.ClaimQueuedBatch(w.ctx, w.convs[boss], false, 0, w.tick())
		w.must(err)
		if len(batch) != 1 || batch[0].TurnID != "goal" {
			t.Fatalf("claimed %+v, want the goal", batch)
		}
		w.must(w.store.MarkQueuedBatchStarted(w.ctx, w.convs[boss], []string{"goal"}, w.tick()))
		w.must(w.store.CompleteQueuedBatch(w.ctx, w.convs[boss], []string{"goal"}, "provider-first", "steer", w.tick()))
	}
	for name, tc := range map[string]struct {
		takeIn     func(*world, domain.SessionID)
		askedAfter bool
		want       domain.SwarmState
	}{
		"sent now, asked before":   {takeIn: sentNow, want: domain.SwarmDone},
		"sent now, asked after":    {takeIn: sentNow, askedAfter: true, want: domain.SwarmOpen},
		"in a batch, asked before": {takeIn: inABatch, want: domain.SwarmDone},
		"in a batch, asked after":  {takeIn: inABatch, askedAfter: true, want: domain.SwarmOpen},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			boss := w.session("shop", domain.KindOrchestrator, "boss")
			w.goal(boss, "first", domain.ConversationMessage{})
			w.run("first")
			w.goal(boss, "goal", domain.ConversationMessage{})
			ask := func() { w.ask(boss, "", "ask", domain.ActivityKindUserInput) }
			if !tc.askedAfter {
				ask()
			}
			tc.takeIn(w, boss)
			if tc.askedAfter {
				ask()
			}
			w.settle("first", domain.TurnStateCompleted)
			w.reader.goals[boss] = status("done", "first", boss)
			w.sweepFor(20*time.Second, nil)
			for _, got := range w.swarms(domain.SwarmFilter{}) {
				want := tc.want
				if got.TurnID == "first" {
					want = domain.SwarmOpen
				}
				if got.State != want {
					t.Errorf("record of %q = %s, want %s", got.TurnID, got.State, want)
				}
			}
		})
	}
}
