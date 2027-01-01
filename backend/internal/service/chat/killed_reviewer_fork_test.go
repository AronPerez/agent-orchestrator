package chat_test

import (
	"sync/atomic"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// killedOnLook makes every look find the reviewer's host blocked, and those that
// killed accepts, counted from 1, find that it was killed together with its agent.
func (r *lostReviewer) killedOnLook(killed func(n int32) bool) (looks *atomic.Int32) {
	looks = &atomic.Int32{}
	r.svc.SetKilledWithAgent(func(id domain.SessionID) bool {
		if id != "review-"+lostReview {
			r.t.Errorf("looked for the host of %q, want only the reviewer's", id)
			return false
		}
		return killed(looks.Add(1))
	})
	return looks
}

// A reviewer killed together with its host cannot start again until the computer
// restarts, but nothing of it runs, so its turn ends.
func TestAKilledReviewersTurnEndsWhenItsConnectionDrops(t *testing.T) {
	r := newLostReviewer(t)
	r.svc.SetLostAgentCheck(func(domain.SessionID) bool { return false }, quickLooks...)
	looks := r.killedOnLook(func(int32) bool { return true })

	r.drop()
	r.svc.WaitForLostAgentChecks()

	r.await(domain.TurnStateFailed)
	if got := looks.Load(); got != 2 {
		t.Fatalf("looked %d times, want the first look and one before the close", got)
	}
	if stops := r.stops.Load(); stops != 0 {
		t.Fatalf("hosts told to stop = %d, want none", stops)
	}
}

func TestAReviewerKilledDuringTheLooksEndsItsTurn(t *testing.T) {
	r := &unprovenReviewer{lostReviewer: newLostReviewer(t)}
	var killed atomic.Bool
	r.killedOnLook(func(int32) bool { return killed.Load() })
	r.lookQuickly()
	r.drop()
	r.svc.WaitForLostAgentChecks()
	r.awaitLooks(3)
	r.await(domain.TurnStateRunning)

	killed.Store(true)

	r.await(domain.TurnStateFailed)
	r.awaitNoLooks()
}

// Another agent can start while a look waits for its turn, so the look asks again.
func TestALookAsksAgainBeforeItEndsAKilledReviewersTurn(t *testing.T) {
	r := newUnprovenReviewer(t)
	r.svc.StopReviewerLooks()
	r.killedOnLook(func(n int32) bool { return n != 2 })

	if done, err := r.svc.LookForReviewer(r.owner(), r.generation(), false); done || err != nil {
		t.Fatalf("look without proof at its close: done=%v err=%v, want it to go on", done, err)
	}
	r.await(domain.TurnStateRunning)
	if done, err := r.svc.LookForReviewer(r.owner(), r.generation(), false); !done || err != nil {
		t.Fatalf("look with proof: done=%v err=%v, want it to end", done, err)
	}
	r.await(domain.TurnStateFailed)
}
