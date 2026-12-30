package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// unprovenReviewer is a lost reviewer that the first looks did not prove gone.
type unprovenReviewer struct {
	*lostReviewer
	proven atomic.Bool
	looks  atomic.Int32
}

func newUnprovenReviewer(t *testing.T) *unprovenReviewer {
	t.Helper()
	r := &unprovenReviewer{lostReviewer: newLostReviewer(t)}
	r.svc.SetReviewerLookInterval(time.Millisecond)
	r.svc.SetLostAgentCheck(func(domain.SessionID) bool { r.looks.Add(1); return r.proven.Load() }, quickLooks...)
	r.drop()
	r.svc.WaitForLostAgentChecks()
	r.await(domain.TurnStateRunning)
	return r
}

// awaitLooks waits for n more looks.
func (r *unprovenReviewer) awaitLooks(n int32) {
	r.t.Helper()
	want := r.looks.Load() + n
	for deadline := time.Now().Add(5 * time.Second); r.looks.Load() < want; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("the service looked %d times, want %d", r.looks.Load(), want)
		}
	}
}

// awaitNoLooks waits until the service has stopped looking.
func (r *unprovenReviewer) awaitNoLooks() {
	r.t.Helper()
	ended := make(chan struct{})
	go func() { r.svc.WaitForReviewerLooks(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the service still looks for the reviewer")
	}
}

func (r *unprovenReviewer) warnings() int {
	return strings.Count(r.log.String(), "reviewer not proven gone")
}

func (r *unprovenReviewer) generation() string {
	r.t.Helper()
	review, found, err := r.st.GetReviewByID(context.Background(), lostReview)
	if err != nil || !found {
		r.t.Fatalf("read the review: found=%v err=%v", found, err)
	}
	return review.ControllerGeneration
}

// Proof that comes after the first looks still ends the turn.
func TestALostReviewersTurnEndsOnLateProof(t *testing.T) {
	r := newUnprovenReviewer(t)
	r.awaitLooks(5)
	r.await(domain.TurnStateRunning)

	r.proven.Store(true)

	r.await(domain.TurnStateFailed)
	r.awaitNoLooks()
	if got := r.warnings(); got != 1 {
		t.Fatalf("warnings = %d, want one for all looks; log:\n%s", got, r.log)
	}
	if stops := r.stops.Load(); stops != 0 {
		t.Fatalf("hosts told to stop = %d, want none", stops)
	}
}

func TestTheServiceStopsLookingForALostReviewer(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, tc := range map[string]struct {
		end   func(r *unprovenReviewer)
		want  []domain.TurnState
		stops int32
	}{
		"once its next agent works": {
			end:  func(r *unprovenReviewer) { r.work(r.owner()) },
			want: []domain.TurnState{failed, running},
		},
		"once its turn is closed": {
			end: func(r *unprovenReviewer) {
				conversation, err := r.st.ConversationForReview(context.Background(), lostReview)
				if err != nil {
					r.t.Fatal(err)
				}
				if _, err := r.st.CleanupOwnedReviewControllerWork(context.Background(), lostReview, conversation.ID, r.generation(), time.Now().UTC()); err != nil {
					r.t.Fatal(err)
				}
			},
			want: []domain.TurnState{failed},
		},
		"once a stop proves its agent gone": {
			end: func(r *unprovenReviewer) {
				r.stopErr = errOnlyHostExited
				if err := r.svc.StopForOwner(context.Background(), r.owner()); err != nil {
					r.t.Fatal(err)
				}
			},
			want:  []domain.TurnState{failed},
			stops: 1,
		},
		"once the service stops": {
			end:  func(r *unprovenReviewer) { r.svc.StopAll(context.Background()) },
			want: []domain.TurnState{running},
		},
		"once the app quits": {
			end: func(r *unprovenReviewer) {
				if err := r.svc.TerminateAll(context.Background()); err != nil {
					r.t.Fatal(err)
				}
			},
			want: []domain.TurnState{running},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnprovenReviewer(t)
			r.awaitLooks(2)

			tc.end(r)
			r.awaitNoLooks()

			r.await(tc.want...)
			if stops := r.stops.Load(); stops != tc.stops {
				t.Fatalf("hosts told to stop = %d, want %d", stops, tc.stops)
			}
			if got := r.warnings(); got != 1 {
				t.Fatalf("warnings = %d, want 1; log:\n%s", got, r.log)
			}
		})
	}
}

// A look for an older reviewer never closes the work of a newer one, even one
// whose host is gone too: that one has a look of its own.
func TestALookForAReviewerLeavesANewerOneAlone(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	r := newUnprovenReviewer(t)
	older := r.generation()
	r.work(r.owner())
	r.await(failed, running)

	for _, proven := range []bool{false, true} {
		r.proven.Store(proven)
		done, err := r.svc.LookForReviewer(r.owner(), older)
		if !done || err != nil {
			t.Fatalf("the look for the older reviewer, host gone %v: done=%v err=%v, want it to end", proven, done, err)
		}
		r.await(failed, running)
	}
	r.awaitNoLooks()
	r.await(failed, running)

	r.proven.Store(false)
	r.drop()
	r.svc.WaitForLostAgentChecks()
	r.awaitLooks(3)
	r.await(failed, running)
	r.proven.Store(true)
	r.await(failed, failed)
	r.awaitNoLooks()
	if stops := r.stops.Load(); stops != 0 {
		t.Fatalf("hosts told to stop = %d, want none", stops)
	}
}

// A stop closes the turn of a reviewer it is not connected to on proof of its
// own, and otherwise leaves the turn to a later look.
func TestStoppingALostReviewer(t *testing.T) {
	for name, tc := range map[string]struct {
		stopErr error
		want    domain.TurnState
	}{
		"its host was killed and its agent is gone": {stopErr: errOnlyHostExited, want: domain.TurnStateFailed},
		"its agent may still work":                  {stopErr: errors.New("its agent is not proven gone"), want: domain.TurnStateRunning},
		"the stop proves nothing":                   {want: domain.TurnStateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnprovenReviewer(t)
			r.stopErr = tc.stopErr
			if err := r.svc.StopForOwner(context.Background(), r.owner()); err != nil {
				t.Fatal(err)
			}
			r.await(tc.want)
			if tc.want.Terminal() {
				return
			}
			r.awaitLooks(3)
			r.await(tc.want)
			r.proven.Store(true)
			r.await(domain.TurnStateFailed)
			r.awaitNoLooks()
			if stops := r.stops.Load(); stops != 1 {
				t.Fatalf("hosts told to stop = %d, want only the one asked for", stops)
			}
		})
	}
}

// A host that hangs can use up all the time its stop has. The turn is still
// closed on proof, and without proof the look still starts.
func TestStoppingALostReviewerOutlivesTheStop(t *testing.T) {
	for name, tc := range map[string]struct {
		stopErr error
		want    domain.TurnState
	}{
		"its agent is gone":        {stopErr: errOnlyHostExited, want: domain.TurnStateFailed},
		"its agent may still work": {stopErr: context.Canceled, want: domain.TurnStateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostReviewer(t)
			var proven atomic.Bool
			r.svc.SetReviewerLookInterval(time.Millisecond)
			r.svc.SetLostAgentCheck(func(domain.SessionID) bool { return proven.Load() })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.stopErr, r.onStop = tc.stopErr, cancel
			r.drop()
			r.svc.WaitForLostAgentChecks()
			r.svc.StopReviewerLooks()

			if err := r.svc.StopForOwner(ctx, r.owner()); err != nil {
				t.Fatal(err)
			}

			if ctx.Err() == nil {
				t.Fatal("the stop left its context alive")
			}
			r.await(tc.want)
			proven.Store(true)
			r.await(domain.TurnStateFailed)
			r.svc.WaitForReviewerLooks()
		})
	}
}
